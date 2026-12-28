// SPDX-FileCopyrightText: 2020 k0s authors
// SPDX-License-Identifier: Apache-2.0

package containerd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	containerruntime "github.com/k0sproject/k0s/internal/cri"
	fswatch "github.com/k0sproject/k0s/internal/os/fs/watch"
	"github.com/k0sproject/k0s/internal/pkg/dir"
	"github.com/k0sproject/k0s/internal/pkg/file"
	internallog "github.com/k0sproject/k0s/internal/pkg/log"
	"github.com/k0sproject/k0s/internal/supervisor"
	"github.com/k0sproject/k0s/internal/sync/activity"
	"github.com/k0sproject/k0s/pkg/component/manager"
	workerconfig "github.com/k0sproject/k0s/pkg/component/worker/config"
	"github.com/k0sproject/k0s/pkg/config"

	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"
)

const containerdTomlHeader = `# k0s_managed=true
# This is a placeholder configuration for k0s managed containerd.
# If you wish to override the config, remove the first line and replace this file with your custom configuration.
# For reference see https://github.com/containerd/containerd/blob/main/docs/man/containerd-config.toml.5.md
`

// Component implements the component interface to manage containerd as a k0s component.
type Component struct {
	LogLevel      string
	K0sVars       *config.CfgVars
	Profile       *workerconfig.Profile
	OCIBundlePath string

	supervisor     *supervisor.Supervisor
	executablePath string
	confPath       string
	importsPath    string

	stop func() error
}

func NewComponent(logLevel string, vars *config.CfgVars, profile *workerconfig.Profile) *Component {
	c := &Component{
		LogLevel:    logLevel,
		K0sVars:     vars,
		Profile:     profile,
		confPath:    defaultConfPath,
		importsPath: DefaultImportsPath,
	}
	return c
}

var _ manager.Component = (*Component)(nil)

// Init extracts the needed binaries
func (c *Component) Init(ctx context.Context) error {
	g, _ := errgroup.WithContext(ctx)

	g.Go(func() (err error) {
		c.executablePath, err = stageExecutable(c.K0sVars.BinDir, "containerd")
		return err
	})
	for _, bin := range additionalExecutableNames {
		g.Go(func() error {
			_, err := stageExecutable(c.K0sVars.BinDir, bin)
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}

	return nil
}

// Run runs containerd.
func (c *Component) Start(ctx context.Context) (err error) {
	log := logrus.WithField("component", "containerd")
	log.Info("Starting containerd")

	if err := c.setupConfig(); err != nil {
		return fmt.Errorf("failed to setup containerd config: %w", err)
	}

	c.supervisor = &supervisor.Supervisor{
		Name:    "containerd",
		BinPath: c.executablePath,
		RunDir:  c.K0sVars.RunDir,
		DataDir: c.K0sVars.DataDir,
		Args: []string{
			"--root=" + filepath.Join(c.K0sVars.DataDir, "containerd"),
			"--state=" + filepath.Join(c.K0sVars.RunDir, "containerd"),
			"--address=" + Address(c.K0sVars.RunDir),
			"--log-level=" + c.LogLevel,
			"--config=" + c.confPath,
		},
	}

	if err := c.supervisor.Supervise(ctx); err != nil {
		return err
	}

	cctx, cancel := context.WithCancelCause(context.Background())
	var wg sync.WaitGroup

	defer func() {
		if err == nil {
			c.stop = func() error {
				cancel(errors.New("containerd component is stopping"))
				err := c.supervisor.Stop()
				wg.Wait()
				return err
			}
		} else {
			cancel(err)
			err = errors.Join(err, c.supervisor.Stop())
			wg.Wait()
		}
	}()

	wg.Go(func() { c.watchDropinConfigs(cctx) })

	log.Debug("Waiting for containerd")
	var lastErr error
	err = wait.ExponentialBackoffWithContext(ctx, wait.Backoff{
		Duration: 100 * time.Millisecond, Factor: 1.2, Jitter: 0.05, Steps: 30,
	}, func(ctx context.Context) (bool, error) {
		rt := containerruntime.NewContainerRuntime(Endpoint(c.K0sVars.RunDir))
		if lastErr = rt.Ping(ctx); lastErr != nil {
			log.WithError(lastErr).Debug("Failed to ping containerd")
			return false, nil
		}

		log.Debug("Successfully pinged containerd")
		return true, nil
	})

	if err != nil {
		if lastErr == nil {
			return fmt.Errorf("failed to ping containerd: %w", err)
		}
		return fmt.Errorf("failed to ping containerd: %w (%w)", err, lastErr)
	}

	return nil
}

func (c *Component) setupConfig() error {
	// Check if the config file is user managed
	// If it is, we should not touch it

	k0sManaged, err := isK0sManagedConfig(c.confPath)
	if err != nil {
		return err
	}

	if !k0sManaged {
		logrus.Infof("containerd config file %s is not k0s managed, skipping config generation", c.confPath)
		return nil
	}
	if err := dir.Init(filepath.Dir(c.confPath), 0755); err != nil {
		return fmt.Errorf("can't create containerd config dir: %w", err)
	}
	if err := dir.Init(filepath.Dir(c.importsPath), 0755); err != nil {
		return fmt.Errorf("can't create containerd config imports dir: %w", err)
	}

	configData, err := marshalContainerdConfig(c.importsPath, c.Profile.PauseImage.URI())
	if err != nil {
		return fmt.Errorf("can't marshal containerd config: %w", err)
	}

	if err := file.AtomicWithTarget(c.confPath).
		WithPermissions(0644).
		Do(func(f file.AtomicWriter) error {
			w := bufio.NewWriter(f)
			if _, err := w.WriteString(containerdTomlHeader); err != nil {
				return err
			}
			if _, err := w.Write(configData); err != nil {
				return err
			}
			return w.Flush()
		}); err != nil {
		return fmt.Errorf("can't create containerd config: %w", err)
	}

	return nil
}

func (c *Component) watchDropinConfigs(ctx context.Context) {
	log := logrus.WithField("component", "containerd")
	ctx = internallog.AttachToContext(ctx, log)

	var wg sync.WaitGroup
	defer wg.Wait()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	dropInsChanged, lastDropInChange := activity.Tracker(time.Time{})
	wg.Go(func() {
		activity.Debounce(ctx.Done(), 3*time.Second, lastDropInChange, func(activity time.Time) {
			c.restart(ctx)
		})
	})

	var established bool
	for {
		log.Info("Starting to watch for drop-ins")
		if err := fswatch.Dir(ctx, c.importsPath, fswatch.HandlerFunc(func(e fswatch.Event) {
			// Skip the first establishment, as containerd just read the
			// drop-ins itself on startup. Note that there _is_ a race window
			// between that read and the watch becoming active, which we
			// currently accept. Later establishments always fire, to catch up
			// on changes made while no watch was active.
			if _, ok := e.(*fswatch.Established); ok && !established {
				established = true
				return
			}

			dropInsChanged(time.Now())
		})); err != nil {
			log.WithError(err).Error("Failed to watch for drop-ins, retrying after backoff")
			select {
			case <-time.After(wait.Jitter(25*time.Second, 0.4)):
				continue
			case <-ctx.Done():
			}
		}

		log.Infof("Stopped to watch for drop-ins (%v)", context.Cause(ctx))
		return
	}
}

func (c *Component) restart(ctx context.Context) {
	log := logrus.WithFields(logrus.Fields{"component": "containerd", "phase": "restart"})

	log.Info("restart requested")
	p := c.supervisor.GetProcess()
	err := p.Signal(syscall.SIGHUP)
	if err == nil {
		return
	}
	if !errors.Is(err, errors.ErrUnsupported) {
		log.WithError(err).Error("failed to send SIGHUP")
	}

	// Fall back to a full stop/start cycle
	if err := c.supervisor.Stop(); err != nil {
		log.WithError(err).Error("Failed to stop containerd")
	}
	if err := c.supervisor.Supervise(ctx); err != nil {
		log.WithError(err).Error("Failed to restart containerd")
	}
}

// Stop stops containerd.
func (c *Component) Stop() error {
	if stop := c.stop; stop != nil {
		return stop()
	}
	return nil
}

// isK0sManagedConfig checks if the config file is k0s managed:
//   - If the config file doesn't exist, it's k0s managed.
//   - If the config file starts with the magic marker line "# k0s_managed=true",
//     it's k0s managed.
func isK0sManagedConfig(path string) (_ bool, err error) {
	// If the file does not exist, it's k0s managed (new install)
	if !file.Exists(path) {
		return true, nil
	}
	// Check if the config file has the magic marker
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	scanner := bufio.NewScanner(f)
	if scanner.Scan() && scanner.Text() == "# k0s_managed=true" {
		return true, nil
	}
	return false, scanner.Err()
}
