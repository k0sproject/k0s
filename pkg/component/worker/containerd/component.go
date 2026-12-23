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

	"github.com/fsnotify/fsnotify"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"

	containerruntime "github.com/k0sproject/k0s/internal/cri"
	"github.com/k0sproject/k0s/internal/debounce"
	"github.com/k0sproject/k0s/internal/pkg/dir"
	"github.com/k0sproject/k0s/internal/pkg/file"
	"github.com/k0sproject/k0s/internal/supervisor"
	"github.com/k0sproject/k0s/pkg/component/manager"
	workerconfig "github.com/k0sproject/k0s/pkg/component/worker/config"

	"k8s.io/apimachinery/pkg/util/wait"
)

const containerdTomlHeader = `# k0s_managed=true
# This is a placeholder configuration for k0s managed containerd.
# If you wish to override the config, remove the first line and replace this file with your custom configuration.
# For reference see https://github.com/containerd/containerd/blob/main/docs/man/containerd-config.toml.5.md
`

// Configuration for the containerd component.
type Config struct {
	K0sBinDir, K0sRunDir, K0sDataDir string
	LogLevel                         string
	Profile                          *workerconfig.Profile
	AppArmor                         AppArmorConfig
}

// Component implements the component interface to manage containerd as a k0s component.
type Component struct {
	cfg           *Config
	OCIBundlePath string

	supervisor     *supervisor.Supervisor
	executablePath string
	starter        supervisor.ProcessStarter
	confPath       string
	importsPath    string

	stop func() error
}

func NewComponent(cfg *Config) *Component {
	return &Component{
		cfg:         cfg,
		confPath:    defaultConfPath,
		importsPath: DefaultImportsPath,
	}
}

var _ manager.Component = (*Component)(nil)

// Init extracts the needed binaries
func (c *Component) Init(ctx context.Context) error {
	g, _ := errgroup.WithContext(ctx)

	g.Go(func() (err error) {
		c.executablePath, err = stageExecutable(c.cfg.K0sBinDir, "containerd")
		return err
	})
	for _, bin := range additionalExecutableNames {
		g.Go(func() error {
			_, err := stageExecutable(c.cfg.K0sBinDir, bin)
			return err
		})
	}
	g.Go(func() (err error) {
		if c.starter, err = c.setupAppArmor(ctx); err != nil {
			return fmt.Errorf("failed to set up AppArmor: %w", err)
		}
		return nil
	})

	return g.Wait()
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
		RunDir:  c.cfg.K0sRunDir,
		DataDir: c.cfg.K0sDataDir,
		Args: []string{
			"--root=" + filepath.Join(c.cfg.K0sDataDir, "containerd"),
			"--state=" + filepath.Join(c.cfg.K0sRunDir, "containerd"),
			"--address=" + Address(c.cfg.K0sRunDir),
			"--log-level=" + c.cfg.LogLevel,
			"--config=" + c.confPath,
		},
		Starter: c.starter,
	}

	if err := c.supervisor.Supervise(ctx); err != nil {
		return err
	}

	cctx, cancel := context.WithCancelCause(context.Background())
	var wg sync.WaitGroup
	stop := func() error {
		cancel(errors.New("containerd component is stopping"))
		err := c.supervisor.Stop()
		wg.Wait()
		return err
	}

	defer func() {
		if err == nil {
			c.stop = stop
		} else {
			err = errors.Join(err, stop())
		}
	}()

	wg.Go(func() {
		wait.UntilWithContext(cctx, c.watchDropinConfigs, 30*time.Second)
		log.Info("Stopped to watch for drop-ins")
	})

	log.Debug("Waiting for containerd")
	var lastErr error
	err = wait.ExponentialBackoffWithContext(ctx, wait.Backoff{
		Duration: 100 * time.Millisecond, Factor: 1.2, Jitter: 0.05, Steps: 30,
	}, func(ctx context.Context) (bool, error) {
		rt := containerruntime.NewContainerRuntime(Endpoint(c.cfg.K0sRunDir))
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

	configData, err := marshalContainerdConfig(c.importsPath, c.cfg.Profile.PauseImage.URI())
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
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		log.WithError(err).Error("failed to create watcher for drop-ins")
		return
	}
	defer watcher.Close()

	err = watcher.Add(c.importsPath)
	if err != nil {
		log.WithError(err).Error("failed to watch for drop-ins")
		return
	}

	debouncer := debounce.Debouncer[fsnotify.Event]{
		Input:   watcher.Events,
		Timeout: 3 * time.Second,
		Filter: func(item fsnotify.Event) bool {
			switch item.Op {
			case fsnotify.Create, fsnotify.Remove, fsnotify.Write, fsnotify.Rename:
				return true
			default:
				return false
			}
		},
		Callback: func(fsnotify.Event) { c.restart(ctx) },
	}

	// Consume and log any errors from watcher
	go func() {
		for {
			err, ok := <-watcher.Errors
			if !ok {
				return
			}
			log.WithError(err).Error("error while watching drop-ins")
		}
	}()

	log.Infof("started to watch events on %s", c.importsPath)

	err = debouncer.Run(ctx)
	if err != nil {
		log.WithError(err).Warn("dropin watch bouncer exited with error")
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
