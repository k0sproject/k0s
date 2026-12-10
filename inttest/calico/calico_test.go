// SPDX-FileCopyrightText: 2021 k0s authors
// SPDX-License-Identifier: Apache-2.0

package calico

import (
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/yaml"

	"github.com/k0sproject/k0s/inttest/common"
	"github.com/k0sproject/k0s/inttest/common/ociimages"
	"github.com/k0sproject/k0s/pkg/apis/k0s/v1beta1"
)

// The MTU of the nodes' network interface, below the usual 1500.
const hostMTU = 1400

type CalicoSuite struct {
	common.BootlooseSuite
	isIPv6Only bool
}

func (s *CalicoSuite) TestK0sGetsUp() {
	ctx := s.Context()

	{
		clusterCfg := &v1beta1.ClusterConfig{
			Spec: &v1beta1.ClusterSpec{
				Network: func() *v1beta1.Network {
					network := v1beta1.DefaultNetwork()
					network.Provider = "calico"
					network.Calico = &v1beta1.Calico{
						MTU: 0, // let Calico detect the MTU on each node
						EnvVars: map[string]string{
							"TEST_BOOL_VAR":   "true",
							"TEST_INT_VAR":    "42",
							"TEST_STRING_VAR": "test",
							// TMP DEBUG: max calico-node log level. These overwrite the
							// "info" default set earlier in the calico-node DaemonSet.
							"FELIX_LOGSEVERITYSCREEN": "Debug",
							"CALICO_STARTUP_LOGLEVEL": "DEBUG",
						},
					}
					return network
				}(),
			},
		}
		if s.isIPv6Only {
			clusterCfg.Spec.Network.PodCIDR = "fd00::/108"
			clusterCfg.Spec.Network.ServiceCIDR = "fd01::/108"
		}

		config, err := yaml.Marshal(clusterCfg)
		s.Require().NoError(err)
		s.WriteFileContent(s.ControllerNode(0), "/tmp/k0s.yaml", config)
	}

	// Use a host MTU below 1500, so that the default overlay MTU (1450) won't
	// fit into the tunnel. The MTU is set to 0 in the cluster config, so
	// Calico has to detect it on each node.
	setMTU := "ip link set dev eth0 mtu " + strconv.Itoa(hostMTU)
	_, err := s.RunCommandController(0, setMTU)
	s.Require().NoError(err, "failed to set MTU on controller 0")
	for i := range s.WorkerCount {
		_, err := s.RunCommandWorker(i, setMTU)
		s.Require().NoError(err, "failed to set MTU on worker %d", i)
	}

	s.Require().NoError(s.InitController(0, "--config=/tmp/k0s.yaml", "--feature-gates=IPv6SingleStack=true"))

	if s.isIPv6Only {
		s.T().Log("Setting up IPv6 DNS for workers")
		common.ConfigureIPv6ResolvConf(&s.BootlooseSuite)
	}
	s.Require().NoError(s.RunWorkers())

	restConfig, err := s.GetKubeConfig(s.ControllerNode(0), "")
	s.NoError(err)
	kc, err := kubernetes.NewForConfig(restConfig)
	s.Require().NoError(err)

	// TMP DEBUG: watch the metrics-server pods and probe them from inside their netns.
	probeCtx, cancelProbe := context.WithCancel(ctx)
	probeDone := make(chan struct{})
	go func() {
		defer close(probeDone)
		s.debugMetricsServerProbe(probeCtx, kc)
	}()
	defer func() {
		cancelProbe()
		<-probeDone
	}()

	err = s.WaitForNodeReady("worker0", kc)
	s.NoError(err)

	err = s.WaitForNodeReady("worker1", kc)
	s.NoError(err)

	calicoDaemonset, err := kc.AppsV1().DaemonSets(metav1.NamespaceSystem).Get(ctx, "calico-node", metav1.GetOptions{})
	s.Require().NoError(err)
	var calicoCustomEnvVarsFound int
	for _, v := range calicoDaemonset.Spec.Template.Spec.Containers[0].Env {
		if v.Name == "TEST_BOOL_VAR" || v.Name == "TEST_INT_VAR" || v.Name == "TEST_STRING_VAR" {
			calicoCustomEnvVarsFound++
		}
	}
	s.Equal(3, calicoCustomEnvVarsFound, "expecting to see custom calico env vars")

	s.AssertSomeKubeSystemPods(kc)

	s.T().Log("waiting to see calico pods ready")
	s.NoError(common.WaitForDaemonSet(ctx, kc, "calico-node", metav1.NamespaceSystem), "calico did not start")
	s.Require().NoError(common.VerifyKonnectivityMesh(ctx, restConfig, kc, s.T(), uint(s.ControllerCount), uint(s.WorkerCount)), "While verifying konnectivity mesh")

	createdTargetPod, err := kc.CoreV1().Pods(metav1.NamespaceDefault).Create(ctx, &corev1.Pod{
		TypeMeta:   metav1.TypeMeta{Kind: "Pod", APIVersion: "v1"},
		ObjectMeta: metav1.ObjectMeta{Name: "nginx"},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name:  "nginx",
				Image: ociimages.Nginx,
				ReadinessProbe: &corev1.Probe{
					ProbeHandler: corev1.ProbeHandler{
						HTTPGet: &corev1.HTTPGetAction{
							Path:   "/",
							Port:   intstr.FromInt(80),
							Scheme: corev1.URISchemeHTTP,
						},
					},
				},
			}},
			NodeSelector: map[string]string{
				"kubernetes.io/hostname": "worker0",
			},
		},
	}, metav1.CreateOptions{})
	s.Require().NoError(err)
	s.Require().NoError(common.WaitForPod(ctx, kc, "nginx", metav1.NamespaceDefault), "nginx pod did not start")

	targetPod, err := kc.CoreV1().Pods(createdTargetPod.Namespace).Get(ctx, createdTargetPod.Name, metav1.GetOptions{})
	s.Require().NoError(err)

	alpineImage, err := ociimages.Alpine(ctx)
	s.Require().NoError(err)
	sourcePod, err := kc.CoreV1().Pods(metav1.NamespaceDefault).Create(ctx, &corev1.Pod{
		TypeMeta:   metav1.TypeMeta{Kind: "Pod", APIVersion: "v1"},
		ObjectMeta: metav1.ObjectMeta{Name: "alpine"},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name:    "alpine",
				Image:   alpineImage,
				Command: []string{"sleep", "infinity"},
			}},
			NodeSelector: map[string]string{
				"kubernetes.io/hostname": "worker1",
			},
		},
	}, metav1.CreateOptions{})
	s.Require().NoError(err)
	s.NoError(common.WaitForPod(ctx, kc, "alpine", metav1.NamespaceDefault), "alpine pod did not start")

	s.Run("pod MTU matches the tunnel MTU", func() {
		// VXLAN adds 50 bytes of overhead over IPv4 and 70 bytes over IPv6.
		tunnelDevice, expectedMTU := "vxlan.calico", hostMTU-50
		if s.isIPv6Only {
			tunnelDevice, expectedMTU = "vxlan-v6.calico", hostMTU-70
		}
		tunnelMTU, err := s.RunCommandWorker(1, "cat /sys/class/net/"+tunnelDevice+"/mtu")
		s.Require().NoError(err)
		podMTU, err := common.PodExecCmdOutput(kc, restConfig, sourcePod.Name, sourcePod.Namespace, "cat /sys/class/net/eth0/mtu")
		s.Require().NoError(err)
		podMTU = strings.TrimSpace(podMTU)

		s.T().Logf("Host MTU: %d, tunnel MTU: %s, pod MTU: %s", hostMTU, tunnelMTU, podMTU)
		s.Equal(strconv.Itoa(expectedMTU), tunnelMTU, "MTU of %s doesn't fit the host MTU", tunnelDevice)
		s.Equal(tunnelMTU, podMTU, "pod MTU doesn't match the MTU of %s", tunnelDevice)
	})

	err = wait.PollImmediateWithContext(ctx, 100*time.Millisecond, time.Minute, func(ctx context.Context) (done bool, err error) {
		out, err := common.PodExecCmdOutput(kc, restConfig, sourcePod.Name, sourcePod.Namespace,
			"/usr/bin/wget -qO- "+net.JoinHostPort(targetPod.Status.PodIP, "80"))
		if err != nil {
			s.T().Log("Error calling nginx pod:", err)
			return false, nil
		}
		s.T().Log("server response", out)
		return strings.Contains(out, "Welcome to nginx"), nil
	})
	s.Require().NoError(err)

	// After the tests finished, verify that there are no restarted pods
	for _, err := range common.VerifyNoRestartedPods(ctx, kc) {
		s.NoError(err)
	}
}

// debugMetricsServerProbe watches the metrics-server pods and, once one has an
// IP and a node, SSHes into that node, enters the pod's network namespace with
// nsenter and curls the pod IP from there. It only logs, it never fails the test.
// TMP DEBUG.
func (s *CalicoSuite) debugMetricsServerProbe(ctx context.Context, kc kubernetes.Interface) {
	watcher, err := kc.CoreV1().Pods(metav1.NamespaceSystem).Watch(ctx, metav1.ListOptions{LabelSelector: "k8s-app=metrics-server"})
	if err != nil {
		s.T().Logf("TMP DEBUG: watching metrics-server pods failed: %v", err)
		return
	}
	defer watcher.Stop()

	probed := make(map[types.UID]bool)
	for ev := range watcher.ResultChan() {
		pod, ok := ev.Object.(*corev1.Pod)
		if !ok || pod.Status.PodIP == "" || pod.Spec.NodeName == "" || probed[pod.UID] {
			continue
		}
		probed[pod.UID] = true
		s.T().Logf("TMP DEBUG: metrics-server pod %s has IP %s on node %s", pod.Name, pod.Status.PodIP, pod.Spec.NodeName)
		out, err := s.nsenterCurlPod(ctx, pod.Spec.NodeName, pod.Status.PodIP)
		s.T().Logf("TMP DEBUG: curl from pod netns of %s: err=%v\n%s", pod.Name, err, out)
	}
}

// nsenterCurlPod runs on the node: finds the metrics-server pod sandbox via
// crictl, takes its init PID and runs curl with nsenter -n -t <pid>.
// TMP DEBUG.
func (s *CalicoSuite) nsenterCurlPod(ctx context.Context, node, podIP string) (string, error) {
	conn, err := s.SSH(ctx, node)
	if err != nil {
		return "", fmt.Errorf("ssh to %s: %w", node, err)
	}
	defer conn.Disconnect()

	// crictl is not on the worker's PATH, so find the process whose network
	// namespace owns the pod IP instead: nsenter into each distinct netns on
	// the node and check for the address. TMP DEBUG.
	script := fmt.Sprintf(`set -u
PODIP="%s"
PID=""
SEEN=""
for p in $(ls /proc | grep -E '^[0-9]+$'); do
  ns=$(readlink /proc/$p/ns/net 2>/dev/null) || continue
  case " $SEEN " in *" $ns "*) continue;; esac
  SEEN="$SEEN $ns"
  if nsenter -n -t "$p" -- ip addr 2>/dev/null | grep -q "$PODIP"; then PID=$p; break; fi
done
echo "pod netns pid=$PID ($(readlink /proc/$PID/ns/net 2>/dev/null))"
echo "host netns: $(readlink /proc/self/ns/net)"
if [ -z "$PID" ]; then echo "no netns with $PODIP found"; exit 1; fi
nsenter -n -t "$PID" -- sh -c 'echo "inside: $(readlink /proc/self/ns/net)"; ip -6 addr show | grep -E "inet6 fd00" ; curl -sk -m 10 -i "https://[%s]:10250/livez" 2>&1; echo "curl exit=$?"'`, podIP, podIP)
	return conn.ExecWithOutput(ctx, script)
}

func TestCalicoSuite(t *testing.T) {
	s := CalicoSuite{
		BootlooseSuite: common.BootlooseSuite{
			ControllerCount: 1,
			WorkerCount:     2,
		},
	}

	if strings.Contains(os.Getenv("K0S_INTTEST_TARGET"), "ipv6") {
		t.Log("Configuring IPv6 only networking")
		s.isIPv6Only = true
		s.Networks = []string{"bridge-ipv6"}
		s.AirgapImageBundleMountPoints = []string{"/var/lib/k0s/images/bundle.tar"}
		s.K0sExtraImageBundleMountPoints = []string{"/var/lib/k0s/images/ipv6.tar"}
	}
	suite.Run(t, &s)
}
