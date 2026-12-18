// SPDX-FileCopyrightText: 2022 k0s authors
// SPDX-License-Identifier: Apache-2.0

package workerconfig

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"math"
	"net"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	k0snet "github.com/k0sproject/k0s/internal/pkg/net"
	"github.com/k0sproject/k0s/pkg/apis/k0s/v1beta1"
	"github.com/k0sproject/k0s/pkg/applier"
	"github.com/k0sproject/k0s/pkg/component/controller/leaderelector"
	"github.com/k0sproject/k0s/pkg/component/featuregates"
	"github.com/k0sproject/k0s/pkg/component/manager"
	workerconfig "github.com/k0sproject/k0s/pkg/component/worker/config"
	"github.com/k0sproject/k0s/pkg/config"
	"github.com/k0sproject/k0s/pkg/constant"
	kubeutil "github.com/k0sproject/k0s/pkg/kubernetes"
	"github.com/k0sproject/k0s/pkg/kubernetes/watch"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/apimachinery/pkg/util/wait"
	kubeletv1beta1 "k8s.io/kubelet/config/v1beta1"

	"github.com/sirupsen/logrus"
	"sigs.k8s.io/yaml"
)

type resources = []*unstructured.Unstructured

type updateFunc = func(*snapshot) chan<- error

// Reconciler maintains ConfigMaps that hold configuration to be
// used on k0s worker nodes, depending on their selected worker profile.
type Reconciler struct {
	log logrus.FieldLogger

	clusterDomain           string
	clusterDNSIP            net.IP
	clientFactory           kubeutil.ClientFactoryInterface
	leaderElector           leaderelector.Interface
	konnectivityEnabled     bool
	autopilotDisabled       bool
	k0sCloudProviderEnabled bool
	primaryAddressFamily    v1beta1.PrimaryAddressFamilyType

	mu    sync.Mutex
	state reconcilerState

	// valid when initialized
	apply func(context.Context, resources) error

	// valid when started
	updates     chan<- updateFunc
	requestStop func()
	stopped     <-chan struct{}
}

var (
	_ manager.Component  = (*Reconciler)(nil)
	_ manager.Reconciler = (*Reconciler)(nil)
)

type reconcilerState string

var (
	reconcilerCreated     reconcilerState = "created"
	reconcilerInitialized reconcilerState = "initialized"
	reconcilerStarted     reconcilerState = "started"
	reconcilerStopped     reconcilerState = "stopped"
)

// NewReconciler creates a new reconciler for worker configurations.
func NewReconciler(k0sVars *config.CfgVars, nodeConfig *v1beta1.ClusterConfig, clientFactory kubeutil.ClientFactoryInterface, leaderElector leaderelector.Interface, konnectivityEnabled, autopilotDisabled, k0sCloudProviderEnabled bool) (*Reconciler, error) {
	log := logrus.WithFields(logrus.Fields{"component": "workerconfig.Reconciler"})

	clusterDNSIPString, err := nodeConfig.Spec.Network.DNSAddress(nodeConfig.Spec.PrimaryAddressFamily())
	if err != nil {
		return nil, err
	}
	clusterDNSIP := net.ParseIP(clusterDNSIPString)
	if clusterDNSIP == nil {
		return nil, fmt.Errorf("not an IP address: %q", clusterDNSIPString)
	}

	reconciler := &Reconciler{
		log: log,

		clusterDomain:           nodeConfig.Spec.Network.ClusterDomain,
		clusterDNSIP:            clusterDNSIP,
		clientFactory:           clientFactory,
		leaderElector:           leaderElector,
		konnectivityEnabled:     konnectivityEnabled,
		autopilotDisabled:       autopilotDisabled,
		k0sCloudProviderEnabled: k0sCloudProviderEnabled,
		primaryAddressFamily:    nodeConfig.Spec.PrimaryAddressFamily(),

		state: reconcilerCreated,
	}

	return reconciler, nil
}

// Init implements [manager.Component].
func (r *Reconciler) Init(context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.state != reconcilerCreated {
		return fmt.Errorf("cannot initialize, not created: %s", r.state)
	}

	clientFactory := r.clientFactory
	apply := func(ctx context.Context, resources resources) error {
		return (&applier.Stack{
			Name:      fmt.Sprintf("k0s-%s-%s", constant.WorkerConfigComponentName, constant.KubernetesMajorMinorVersion),
			Clients:   applier.NewClients(clientFactory),
			Resources: resources,
		}).Apply(ctx, true)
	}

	r.apply = apply
	r.state = reconcilerInitialized

	return nil
}

// Start implements [manager.Component].
func (r *Reconciler) Start(context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.state != reconcilerInitialized {
		return fmt.Errorf("cannot start, not initialized: %s", r.state)
	}

	// Setup the updates channel. Updates may be sent via the reconcile()
	// method. The reconciliation goroutine will pick them up for processing.
	updates := make(chan updateFunc, 1)

	// Setup the reconciliation goroutine. It will read the state changes from
	// the update channel and apply those to the desired state. Changes will be
	// applied whenever the last reconciled state differs from the desired
	// state.
	reconcilerCtx, cancelReconciler := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	apply := r.apply
	go func() {
		defer close(stopped)
		defer r.log.Info("Reconciliation loop done")
		r.log.Info("Starting reconciliation loop")
		r.runReconcileLoop(reconcilerCtx, updates, apply)
	}()

	go func() {
		wait.UntilWithContext(reconcilerCtx, func(ctx context.Context) {
			err := r.reconcileAPIServers(ctx, updates, stopped)
			// Log any reconciliation errors, but only if they don't
			// indicate that the reconciler has been stopped concurrently.
			if err != nil && !errors.Is(err, reconcilerCtx.Err()) && !errors.Is(err, errStoppedConcurrently) {
				r.log.WithError(err).Error("Failed to reconcile API server addresses")
			}
		}, 10*time.Second)
	}()
	// React to leader elector changes. Enforce a reconciliation whenever the
	// lease is acquired.
	r.leaderElector.AddAcquiredLeaseCallback(func() {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 1*time.Minute)
			defer cancel()

			err := reconcile(ctx, updates, stopped, func(s *snapshot) {
				s.serial++
			})

			// Log any reconciliation errors, but only if they don't indicate
			// that the reconciler has been stopped concurrently.
			if err != nil && !errors.Is(err, errStoppedConcurrently) {
				r.log.WithError(err).Error("Failed to reconcile after having acquired the leader lease")
			}
		}()
	})

	// Store the started state
	r.apply = nil
	r.updates = updates
	r.requestStop = cancelReconciler
	r.stopped = stopped
	r.state = reconcilerStarted

	return nil
}

// runReconcileLoop executes the main reconciliation loop. The loop will exit
// when the context is done.
//
// The loop works as follows:
//   - Receive any updates from the channel
//   - Apply the updates to the desired state
//   - Compare the desired state to the last reconciled state
//   - Reconcile the desired state
//   - Send back the outcome of the reconciliation to the channel provided by
//     the update function
//
// Reconciliation may be skipped if:
//   - The desired state hasn't been fully collected yet
//   - The leader lease isn't acquired
//   - The last applied state is identical to the desired state
//
// Any failed reconciliations will be retried roughly every minute, until they
// succeed.
func (r *Reconciler) runReconcileLoop(ctx context.Context, updates <-chan updateFunc, apply func(context.Context, resources) error) {
	var desiredState, reconciledState snapshot

	runReconciliation := func() error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%w while processing reconciliation", errStoppedConcurrently)
		}

		if !r.leaderElector.IsLeader() {
			r.log.Debug("Skipping reconciliation, not the leader")
			return nil
		}

		if desiredState.configSnapshot == nil || len(desiredState.apiServers) < 1 {
			r.log.Debug("Skipping reconciliation, snapshot not yet complete")
			return nil
		}

		if reflect.DeepEqual(&reconciledState, &desiredState) {
			r.log.Debug("Skipping reconciliation, nothing changed")
			return nil
		}

		stateToReconcile := desiredState.DeepCopy()
		resources, err := r.generateResources(stateToReconcile)
		if err != nil {
			return fmt.Errorf("failed to generate resources for worker configuration: %w", err)
		}

		r.log.Debug("Updating worker configuration ...")

		err = apply(ctx, resources)
		if err != nil {
			return fmt.Errorf("failed to apply resources for worker configuration: %w", err)
		}

		stateToReconcile.DeepCopyInto(&reconciledState)

		r.log.Info("Worker configuration updated")
		return nil
	}

	retryTicker := time.NewTicker(60 * time.Second)
	defer retryTicker.Stop()

	var lastRecoFailed bool

	for {
		select {
		case update := <-updates:
			done := update(&desiredState)
			func() {
				defer close(done)
				err := runReconciliation()
				done <- err
				lastRecoFailed = err != nil
			}()

		case <-ctx.Done():
			return // stop requested

		case <-retryTicker.C: // Retry failed reconciliations every minute
			if lastRecoFailed {
				if err := runReconciliation(); err != nil {
					r.log.WithError(err).Error("Failed to recover from previously failed reconciliation")
					continue
				}

				lastRecoFailed = false
			}
		}
	}
}

// Reconcile implements [manager.Reconciler].
func (r *Reconciler) Reconcile(ctx context.Context, cluster *v1beta1.ClusterConfig) error {
	updates, stopped, err := func() (chan<- updateFunc, <-chan struct{}, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.state != reconcilerStarted {
			return nil, nil, fmt.Errorf("cannot reconcile, not started: %s", r.state)
		}
		return r.updates, r.stopped, nil
	}()
	if err != nil {
		return err
	}

	configSnapshot := takeConfigSnapshot(cluster.Spec)

	return reconcile(ctx, updates, stopped, func(s *snapshot) {
		s.configSnapshot = &configSnapshot
	})
}

var errStoppedConcurrently = errors.New("stopped concurrently")

// reconcile enqueues the given update and awaits its reconciliation.
func reconcile(ctx context.Context, updates chan<- updateFunc, stopped <-chan struct{}, update func(*snapshot)) error {
	recoDone := make(chan error, 1)

	select {
	case updates <- func(s *snapshot) chan<- error { update(s); return recoDone }:
		break
	case <-stopped:
		return fmt.Errorf("%w while trying to enqueue state update", errStoppedConcurrently)
	case <-ctx.Done():
		return fmt.Errorf("%w while trying to enqueue state update", ctx.Err())
	}

	select {
	case err := <-recoDone:
		return err
	case <-stopped:
		return fmt.Errorf("%w while waiting for reconciliation to finish", errStoppedConcurrently)
	case <-ctx.Done():
		return fmt.Errorf("%w while waiting for reconciliation to finish", ctx.Err())
	}
}

// Stop implements [manager.Component].
func (r *Reconciler) Stop() error {
	r.log.Debug("Stopping")

	stopped, err := func() (<-chan struct{}, error) {
		r.mu.Lock()
		defer r.mu.Unlock()

		switch r.state {
		case reconcilerStarted:
			go r.requestStop()
			r.updates = nil
			r.requestStop = nil
			r.state = reconcilerStopped
			return r.stopped, nil

		case reconcilerStopped:
			return r.stopped, nil

		default:
			return nil, fmt.Errorf("cannot stop: %s", r.state)
		}
	}()
	if err != nil {
		return err
	}

	<-stopped
	r.log.Info("Stopped")
	return nil
}

func (r *Reconciler) reconcileAPIServers(ctx context.Context, updates chan<- updateFunc, stopped <-chan struct{}) error {
	client, err := r.clientFactory.GetClient()
	if err != nil {
		return err
	}

	return watch.Endpoints(client.CoreV1().Endpoints(metav1.NamespaceDefault)).
		WithObjectName("kubernetes").
		Until(ctx, func(endpoints *corev1.Endpoints) (bool, error) {
			apiServers, err := extractAPIServerAddresses(endpoints)
			if err != nil {
				return false, err
			}

			return false, reconcile(ctx, updates, stopped, func(s *snapshot) { s.apiServers = apiServers })
		})
}

func extractAPIServerAddresses(endpoints *corev1.Endpoints) ([]k0snet.HostPort, error) {
	var warnings []error
	apiServers := []k0snet.HostPort{}

	for sIdx, subset := range endpoints.Subsets {
		var ports []uint16
		for pIdx, port := range subset.Ports {
			// FIXME: is a more sophisticated port detection required?
			// E.g. does the service object need to be inspected?
			if port.Protocol != corev1.ProtocolTCP || port.Name != "https" {
				continue
			}

			if port.Port < 0 || port.Port > math.MaxUint16 {
				path := field.NewPath("subsets").Index(sIdx).Child("ports").Index(pIdx).Child("port")
				warning := field.Invalid(path, port.Port, "out of range")
				warnings = append(warnings, warning)
				continue
			}

			ports = append(ports, uint16(port.Port))
		}

		if len(ports) < 1 {
			path := field.NewPath("subsets").Index(sIdx)
			warning := field.Forbidden(path, "no suitable TCP/https ports found")
			warnings = append(warnings, warning)
			continue
		}

		for aIdx, address := range subset.Addresses {
			host := address.IP
			if host == "" {
				host = address.Hostname
			}
			if host == "" {
				path := field.NewPath("addresses").Index(aIdx)
				warning := field.Forbidden(path, "neither ip nor hostname specified")
				warnings = append(warnings, warning)
				continue
			}

			for _, port := range ports {
				apiServer, err := k0snet.NewHostPort(host, port)
				if err != nil {
					warnings = append(warnings, fmt.Errorf("%s:%d: %w", host, port, err))
					continue
				}

				apiServers = append(apiServers, *apiServer)
			}
		}
	}

	if len(apiServers) < 1 {
		// Never update the API servers with an empty list. This cannot
		// be right in any case, and would never recover.
		err := errors.New("no API server addresses discovered")
		if warnings := errors.Join(warnings...); warnings != nil {
			err = fmt.Errorf("%w: %w", err, warnings)
		}
		return nil, err
	}

	return apiServers, nil
}

type resource interface {
	runtime.Object
	metav1.Object
}

func (r *Reconciler) generateResources(snapshot *snapshot) (resources, error) {
	configMaps, err := r.buildConfigMaps(snapshot)
	if err != nil {
		return nil, err
	}

	objects := buildRBACResources(configMaps)
	for _, configMap := range configMaps {
		objects = append(objects, configMap)
	}

	// Ensure a stable order, so that reflect.DeepEqual on slices will work.
	slices.SortFunc(objects, func(l, r resource) int {
		x := strings.Join([]string{l.GetObjectKind().GroupVersionKind().Kind, l.GetNamespace(), l.GetName()}, "/")
		y := strings.Join([]string{r.GetObjectKind().GroupVersionKind().Kind, r.GetNamespace(), r.GetName()}, "/")
		return strings.Compare(x, y)
	})

	resources, err := applier.ToUnstructuredSlice(nil, objects...)
	if err != nil {
		return nil, err
	}

	return resources, nil
}

func (r *Reconciler) buildConfigMaps(snapshot *snapshot) ([]*corev1.ConfigMap, error) {
	workerProfiles := make(map[string]*workerconfig.Profile)

	workerProfile := r.buildProfile(snapshot)
	workerProfiles["default"] = workerProfile

	workerProfile = r.buildProfile(snapshot)
	workerProfile.PauseImage = snapshot.pauseWindowsImage.DeepCopy()
	workerProfile.KubeletConfiguration.CgroupsPerQOS = new(false)
	workerProfile.KubeletConfiguration.KubeReservedCgroup = ""
	workerProfile.KubeletConfiguration.KubeletCgroups = ""
	workerProfiles["default-windows"] = workerProfile

	for _, profile := range snapshot.profiles {
		workerProfile, ok := workerProfiles[profile.Name]
		if !ok {
			workerProfile = r.buildProfile(snapshot)
		}
		if err := yaml.Unmarshal(profile.Config.Raw, &workerProfile.KubeletConfiguration); err != nil {
			return nil, fmt.Errorf("failed to decode worker profile %q: %w", profile.Name, err)
		}
		workerProfiles[profile.Name] = workerProfile
	}

	var configMaps []*corev1.ConfigMap
	for name, workerProfile := range workerProfiles {
		configMap, err := toConfigMap(name, workerProfile)
		if err != nil {
			return nil, fmt.Errorf("failed to generate ConfigMap for worker profile %q: %w", name, err)
		}
		configMaps = append(configMaps, configMap)
	}

	return configMaps, nil
}

func buildRBACResources(configMaps []*corev1.ConfigMap) []resource {
	configMapNames := make([]string, len(configMaps))
	for i, configMap := range configMaps {
		configMapNames[i] = configMap.Name
	}

	// Not strictly necessary, but it guarantees a stable ordering.
	sort.Strings(configMapNames)

	meta := metav1.ObjectMeta{
		Name:      fmt.Sprintf("system:bootstrappers:%s-%s", constant.WorkerConfigComponentName, constant.KubernetesMajorMinorVersion),
		Namespace: metav1.NamespaceSystem,
		Labels:    applier.CommonLabels(constant.WorkerConfigComponentName),
	}

	var objects []resource
	objects = append(objects, &rbacv1.Role{
		ObjectMeta: meta,
		Rules: []rbacv1.PolicyRule{{
			APIGroups:     []string{""},
			Resources:     []string{"configmaps"},
			Verbs:         []string{"get", "list", "watch"},
			ResourceNames: configMapNames,
		}},
	})

	objects = append(objects, &rbacv1.RoleBinding{
		ObjectMeta: meta,
		RoleRef: rbacv1.RoleRef{
			APIGroup: rbacv1.GroupName,
			Kind:     "Role",
			Name:     meta.Name,
		},
		Subjects: []rbacv1.Subject{{
			APIGroup: rbacv1.GroupName,
			Kind:     rbacv1.GroupKind,
			Name:     "system:bootstrappers",
		}, {
			APIGroup: rbacv1.GroupName,
			Kind:     rbacv1.GroupKind,
			Name:     "system:nodes",
		}},
	})

	return objects
}

func (r *Reconciler) buildProfile(snapshot *snapshot) *workerconfig.Profile {
	cipherSuites := make([]string, len(constant.AllowedTLS12CipherSuiteIDs))
	for i, cipherSuite := range constant.AllowedTLS12CipherSuiteIDs {
		cipherSuites[i] = tls.CipherSuiteName(cipherSuite)
	}

	workerProfile := &workerconfig.Profile{
		APIServerAddresses: slices.Clone(snapshot.apiServers),
		KubeletConfiguration: kubeletv1beta1.KubeletConfiguration{
			FeatureGates: featuregates.ToMap(snapshot.featureGates, "kubelet"),
			TypeMeta: metav1.TypeMeta{
				APIVersion: kubeletv1beta1.SchemeGroupVersion.String(),
				Kind:       "KubeletConfiguration",
			},
			ClusterDNS:         []string{r.clusterDNSIP.String()},
			ClusterDomain:      r.clusterDomain,
			KubeReservedCgroup: "system.slice",
			KubeletCgroups:     "/system.slice/containerd.service",
			TLSMinVersion:      "VersionTLS12",
			TLSCipherSuites:    cipherSuites,
			FailSwapOn:         new(false),
			RotateCertificates: true,
			ServerTLSBootstrap: true,
			EventRecordQPS:     new(int32(0)),
			VolumePluginDir:    "/usr/libexec/k0s/kubelet-plugins/volume/exec",
		},
		PauseImage:             snapshot.pauseImage.DeepCopy(),
		NodeLocalLoadBalancing: snapshot.nodeLocalLoadBalancing.DeepCopy(),
		Konnectivity: workerconfig.Konnectivity{
			Enabled:   r.konnectivityEnabled,
			AgentPort: snapshot.konnectivityAgentPort,
		},
		DualStackEnabled:        snapshot.dualStackEnabled,
		AutopilotDisabled:       r.autopilotDisabled,
		K0sCloudProviderEnabled: r.k0sCloudProviderEnabled,
		PrimaryAddressFamily:    r.primaryAddressFamily,
	}

	if workerProfile.NodeLocalLoadBalancing != nil {
		if workerProfile.NodeLocalLoadBalancing.EnvoyProxy != nil &&
			workerProfile.NodeLocalLoadBalancing.EnvoyProxy.ImagePullPolicy == "" {
			workerProfile.NodeLocalLoadBalancing.EnvoyProxy.ImagePullPolicy = snapshot.defaultImagePullPolicy
		}
		if workerProfile.NodeLocalLoadBalancing.Traefik != nil &&
			workerProfile.NodeLocalLoadBalancing.Traefik.ImagePullPolicy == "" {
			workerProfile.NodeLocalLoadBalancing.Traefik.ImagePullPolicy = snapshot.defaultImagePullPolicy
		}
	}

	return workerProfile
}

func toConfigMap(profileName string, profile *workerconfig.Profile) (*corev1.ConfigMap, error) {
	data, err := workerconfig.ToConfigMapData(profile)
	if err != nil {
		return nil, err
	}

	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      fmt.Sprintf("%s-%s-%s", constant.WorkerConfigComponentName, profileName, constant.KubernetesMajorMinorVersion),
			Namespace: metav1.NamespaceSystem,
			Labels: applier.
				CommonLabels(constant.WorkerConfigComponentName).
				With("k0s.k0sproject.io/worker-profile", profileName),
		},
		Data: data,
	}, nil
}
