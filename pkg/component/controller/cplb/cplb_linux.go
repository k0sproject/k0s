// SPDX-FileCopyrightText: 2024 k0s authors
// SPDX-License-Identifier: Apache-2.0

package cplb

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/template"
	"time"

	"github.com/k0sproject/k0s/internal/assets"
	"github.com/k0sproject/k0s/internal/pkg/file"
	"github.com/k0sproject/k0s/internal/pkg/users"
	"github.com/k0sproject/k0s/internal/supervisor"
	k0sAPI "github.com/k0sproject/k0s/pkg/apis/k0s/v1beta1"
	"github.com/k0sproject/k0s/pkg/component/controller/cplb/tcpproxy"
	"github.com/k0sproject/k0s/pkg/config"
	"github.com/k0sproject/k0s/pkg/constant"
	"github.com/sirupsen/logrus"
	"github.com/vishvananda/netlink"
)

const (
	iptablesCommandAppend = "-A"
	iptablesCommandDelete = "-D"
	iptablesCommandCheck  = "-C"
)

// Keepalived is the controller for the keepalived process in the control plane load balancing
type Keepalived struct {
	K0sVars         *config.CfgVars
	Config          *k0sAPI.KeepalivedSpec
	DetailedLogging bool
	LogConfig       bool
	APIPort         int
	KubeConfigPath  string
	Address         string

	keepalivedConfig       *keepalivedConfig
	supervisor             *supervisor.Supervisor
	uid                    int
	executablePath         string
	log                    *logrus.Entry
	configFilePath         string
	virtualServersFilePath string
	reconciler             *CPLBReconciler
	updateCh               chan struct{}
	reconcilerDone         chan struct{}
	proxy                  *tcpproxy.Proxy // nil unless the userspace proxy is running
}

// Init extracts the needed binaries and creates the directories
func (k *Keepalived) Init(_ context.Context) error {
	k.log = logrus.WithField("component", "CPLB")
	if k.Config == nil {
		return nil
	}

	var err error
	k.uid, err = users.LookupUID(constant.KeepalivedUser)
	if err != nil {
		err = fmt.Errorf("failed to lookup UID for %q: %w", constant.KeepalivedUser, err)
		k.uid = users.RootUID
		k.log.WithError(err).Warn("Running keepalived as root")
	}

	k.configFilePath = filepath.Join(k.K0sVars.RunDir, "keepalived.conf")
	k.virtualServersFilePath = filepath.Join(k.K0sVars.RunDir, "keepalived-virtualservers-generated.conf")
	k.executablePath, err = assets.StageExecutable(k.K0sVars.BinDir, "keepalived")
	return err
}

// Start generates the keepalived configuration and starts the keepalived process
func (k *Keepalived) Start(ctx context.Context) error {
	if k.Config == nil || (len(k.Config.VRRPInstances) == 0 && len(k.Config.VirtualServers) == 0) {
		k.log.Warn("No VRRP instances or virtual servers defined, skipping keepalived start")
		return nil
	}

	// IPv6 clusters need labels. We only do this process for IPv6 VIPs
	if err := k.setVirtualIPAddressLabels(); err != nil {
		return fmt.Errorf("failed to set address labels: %w", err)
	}

	// We only need the dummy interface when using IPVS.
	if len(k.Config.VirtualServers) > 0 {
		if err := k.configureDummy(); err != nil {
			return fmt.Errorf("failed to configure dummy interface: %w", err)
		}
	}

	if !k.Config.DisableLoadBalancer {
		k.log.Info("Starting CPLB reconciler")
		updateCh := make(chan struct{}, 1)
		k.reconciler = NewCPLBReconciler(k.KubeConfigPath, k.APIPort, updateCh)
		k.updateCh = updateCh
		if err := k.reconciler.Start(); err != nil {
			return fmt.Errorf("failed to start CPLB reconciler: %w", err)
		}
	}

	k.keepalivedConfig = &keepalivedConfig{
		VRRPInstances:  k.Config.VRRPInstances,
		VirtualServers: k.Config.VirtualServers,
		APIServerPort:  k.APIPort,
		K0sBin:         escapeSingleQuotes(os.Args[0]),
		RunDir:         escapeSingleQuotes(k.K0sVars.RunDir),
	}

	if len(k.Config.VirtualServers) > 0 {
		k.keepalivedConfig.IPVSLoadBalancer = true
	}

	// In order to make the code simpler, we always create the keepalived template
	// without the virtual servers, before starting the reconcile loop
	templ, err := k.getTemplate(k.Config.ConfigTemplateVRRP, KeepalivedVRRPConfigTemplate, "keepalived-vrrp")
	if err != nil {
		return fmt.Errorf("failed to parse keepalived template: %w", err)
	}
	if err := k.generateTemplate(templ, k.configFilePath); err != nil {
		return fmt.Errorf("failed to generate keepalived template: %w", err)
	}

	args := []string{
		"--dont-fork",
		"--use-file",
		k.configFilePath,
		"--no-syslog",
		"--log-console",
	}

	if k.DetailedLogging {
		args = append(args, "--log-detail")
	}
	if k.LogConfig {
		args = append(args, "--dump-conf")
	}

	k.log.Info("Starting keepalived")
	k.supervisor = &supervisor.Supervisor{
		Name:    "keepalived",
		BinPath: k.executablePath,
		Args:    args,
		RunDir:  k.K0sVars.RunDir,
		DataDir: k.K0sVars.DataDir,
		UID:     k.uid,
	}

	if k.reconciler != nil {
		reconcilerDone := make(chan struct{})
		k.reconcilerDone = reconcilerDone
		if len(k.Config.VirtualServers) > 0 {
			templ, err := k.getTemplate(k.Config.ConfigTemplateVS, KeepalivedVirtualServersConfigTemplate, "keepalived-virtualservers")
			if err != nil {
				return fmt.Errorf("failed to parse keepalived template: %w", err)
			}
			if err := k.generateTemplate(templ, k.virtualServersFilePath); err != nil {
				return fmt.Errorf("failed to generate keepalived template: %w", err)
			}
			go func() {
				defer close(reconcilerDone)
				k.watchReconcilerUpdatesKeepalived(ctx, templ)
			}()
		} else {
			if err := k.startReverseProxy(); err != nil {
				return fmt.Errorf("failed to start reverse proxy: %w", err)
			}
			go func() {
				defer close(reconcilerDone)
				k.watchReconcilerUpdatesReverseProxy(ctx)
			}()
		}
	}

	return k.supervisor.Supervise(ctx)
}

// Stops keepalived and cleans up the virtual IPs. This is done so that if the
// k0s controller is stopped, it can still reach the other APIservers on the VIP
func (k *Keepalived) Stop() error {
	// Start returned early without starting anything.
	if k.supervisor == nil {
		return nil
	}

	if k.reconciler != nil {
		k.log.Info("Stopping cplb-reconciler")
		k.reconciler.Stop()
		close(k.updateCh)
		<-k.reconcilerDone
	}

	k.log.Info("Stopping keepalived")
	if err := k.supervisor.Stop(); err != nil {
		k.log.WithError(err).Error("Failed to stop executable")
	}

	if len(k.Config.VirtualServers) > 0 {
		k.log.Info("Deleting dummy interface")
		link, err := netlink.LinkByName(dummyLinkName)
		if err != nil {
			if _, ok := errors.AsType[netlink.LinkNotFoundError](err); ok {
				return nil
			}
			k.log.WithError(err).Errorf("Failed to get link by name %s, attempting to delete it anyway", dummyLinkName)
			link = &netlink.Dummy{
				Name: dummyLinkName,
			}
		}
		return netlink.LinkDel(link)
	}

	// Only clean iptables rules if we are using the userspace reverse proxy
	if k.proxy == nil {
		return nil
	}
	if err := k.proxy.Close(); err != nil {
		return fmt.Errorf("failed to close proxy: %w", err)
	}
	return k.redirectToProxyIPTables(iptablesCommandDelete)
}

// configureDummy creates the dummy interface and sets the virtual IPs on it.
func (k *Keepalived) configureDummy() error {
	var vips []string
	for _, vi := range k.Config.VRRPInstances {
		vips = append(vips, vi.VirtualIPs...)
	}

	if len(vips) > 0 {
		k.log.Info("Creating dummy interface")
		if err := k.ensureDummyInterface(dummyLinkName); err != nil {
			k.log.WithError(err).Error("Failed to create dummy interface")
		}
		// If the dummy interface fails, attempt to define the addresses just
		// in case.
		if err := k.ensureLinkAddresses(dummyLinkName, vips); err != nil {
			return fmt.Errorf("failed to ensure link addresses: %w", err)
		}
	}
	return nil
}

func (k *Keepalived) ensureDummyInterface(linkName string) error {
	link, err := netlink.LinkByName(linkName)
	if err != nil {
		// There are multiple reasons why the link may not be returned besides
		// it not existing. If we don't know what failed log it and attempt to
		// create the link anyway.
		if _, ok := errors.AsType[netlink.LinkNotFoundError](err); !ok {
			k.log.WithError(err).Warnf("Failed to get link by name %s, attempting to create it anyway", linkName)
		}
		return k.createDummyInterface(linkName)
	}

	if _, isDummy := link.(*netlink.Dummy); isDummy {
		return nil
	}

	// This happens if the interface exists but it's not a dummy interface
	if err = netlink.LinkDel(link); err != nil {
		return fmt.Errorf("failed to delete %s: %w", linkName, err)
	}

	return k.createDummyInterface(linkName)
}

func (k *Keepalived) createDummyInterface(linkName string) error {
	link := &netlink.Dummy{
		LinkAttrs: netlink.LinkAttrs{
			Name: linkName,
		},
	}
	return netlink.LinkAdd(link)
}

func (k *Keepalived) ensureLinkAddresses(linkName string, expectedAddresses []string) error {
	link, err := netlink.LinkByName(linkName)
	if err != nil {
		return fmt.Errorf("failed to get link by name %s: %w", linkName, err)
	}

	linkAddrs, strAddrs, err := k.getLinkAddresses(link)
	if err != nil {
		return fmt.Errorf("failed to get addresses for link %s: %w", linkName, err)
	}

	// Remove unexpected addresses
	for i := range linkAddrs {
		strAddr := strAddrs[i]
		linkAddr := linkAddrs[i]
		if !slices.Contains(expectedAddresses, strAddrs[i]) {
			k.log.Infof("Deleting address %s from link %s", strAddr, linkName)
			if err = netlink.AddrDel(link, &linkAddr); err != nil {
				return fmt.Errorf("failed to delete address %s from link %s: %w", linkAddr.IPNet.String(), linkName, err)
			}
		}
	}

	// Add missing expected addresses
	for _, addr := range expectedAddresses {
		if !slices.Contains(strAddrs, addr) {
			if err = k.setLinkIP(addr, linkName, link); err != nil {
				return fmt.Errorf("failed to add address %s to link %s: %w", addr, linkName, err)
			}
		}
	}

	return nil
}

func (k *Keepalived) setLinkIP(addr string, linkName string, link netlink.Link) error {
	ipAddr, _, err := net.ParseCIDR(addr)
	if err != nil {
		return fmt.Errorf("failed to parse CIDR %s: %w", addr, err)
	}

	var mask net.IPMask
	if ipAddr.To4() != nil {
		mask = net.CIDRMask(32, 32)
	} else {
		mask = net.CIDRMask(128, 128)
	}

	linkAddr := &netlink.Addr{
		IPNet: &net.IPNet{
			IP:   ipAddr,
			Mask: mask,
		},
	}

	k.log.Infof("Adding address %s to link %s", addr, linkName)
	if err := netlink.AddrAdd(link, linkAddr); err != nil {
		return fmt.Errorf("failed to add address %s to link %s: %w", addr, linkName, err)
	}
	return nil
}

func (*Keepalived) getLinkAddresses(link netlink.Link) ([]netlink.Addr, []string, error) {
	linkAddrs, err := netlink.AddrList(link, netlink.FAMILY_ALL)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to list addresses for link %s: %w", link.Attrs().Name, err)
	}

	strAddrs := make([]string, len(linkAddrs))
	for i, addr := range linkAddrs {
		strAddrs[i] = addr.IPNet.String()
	}
	return linkAddrs, strAddrs, nil
}

// setVirtualIPAddressLabels sets the labels for the vips to vrrp.AddressLabel
// so that the real IP is preferred.
func (k *Keepalived) setVirtualIPAddressLabels() error {
	for _, vrrp := range k.Config.VRRPInstances {
		for _, vip := range vrrp.VirtualIPs {
			ipAddr, _, err := net.ParseCIDR(vip)
			if err != nil {
				return fmt.Errorf("failed to parse CIDR %s: %w", vip, err)
			}

			// Only set labels for IPv6 addresses
			if ipAddr.To4() != nil {
				continue
			}

			// Set address label for IPv6 VIP
			if err := setAddressLabel(ipAddr, vrrp.AddressLabel); err != nil {
				return fmt.Errorf("failed to set address label for %s: %w", ipAddr, err)
			}
		}
	}
	return nil
}

func (k *Keepalived) generateTemplate(templ *template.Template, path string) error {
	if err := file.AtomicWithTarget(path).
		WithPermissions(0400).
		WithOwner(k.uid).
		Do(func(unbuffered file.AtomicWriter) error {
			w := bufio.NewWriter(unbuffered)
			if err := templ.Execute(w, k.keepalivedConfig); err != nil {
				return err
			}
			return w.Flush()
		}); err != nil {
		return fmt.Errorf("failed to write keepalived config file: %w", err)
	}

	return nil
}

func (k *Keepalived) startReverseProxy() error {
	proxy := &tcpproxy.Proxy{}
	// We don't know how long until we get the first update, so initially we
	// forward everything to localhost
	proxy.SetRoutes(fmt.Sprintf(":%d", k.Config.UserSpaceProxyPort), []tcpproxy.Route{tcpproxy.To(fmt.Sprintf("127.0.0.1:%d", k.APIPort))})
	if err := proxy.Start(); err != nil {
		return fmt.Errorf("failed to start proxy: %w", err)
	}
	k.proxy = proxy
	return k.redirectToProxyIPTables(iptablesCommandAppend)
}

func (k *Keepalived) watchReconcilerUpdatesReverseProxy(ctx context.Context) {
	k.log.Info("Waiting for the first cplb-reconciler update")
	select {
	case <-ctx.Done():
		k.log.WithError(context.Cause(ctx)).Error("Context canceled while starting the reverse proxy")
	case <-k.updateCh:
	}
	k.setProxyRoutes()
	for range k.updateCh {
		k.setProxyRoutes()
	}
}

func (k *Keepalived) setProxyRoutes() {
	routes := []tcpproxy.Route{}
	port := strconv.Itoa(k.APIPort)
	for _, addr := range k.reconciler.GetIPs() {
		routes = append(routes, tcpproxy.To(net.JoinHostPort(addr, port)))
	}

	if len(routes) == 0 {
		k.log.Warn("No healthy API servers found, keeping the previous proxy routes")
		return
	}
	k.proxy.SetRoutes(fmt.Sprintf(":%d", k.Config.UserSpaceProxyPort), routes)
}

// redirectToProxyIPTables adds or deletes the rules redirecting traffic for
// the VIPs to the userspace proxy. Appending skips rules that already exist.
// Errors for one VIP don't prevent processing the remaining ones.
func (k *Keepalived) redirectToProxyIPTables(op string) error {
	var errs []error
	for _, vrrp := range k.Config.VRRPInstances {
		for _, vipCIDR := range vrrp.VirtualIPs {
			vip, _, _ := strings.Cut(vipCIDR, "/")
			ip := net.ParseIP(vip)

			iptablesBin := "iptables"
			if ip != nil && ip.To4() == nil {
				iptablesBin = "ip6tables"
			}
			iptablesBin = filepath.Join(k.K0sVars.BinDir, iptablesBin)

			target, targetOption, targetValue := k.proxyTarget(ip)
			rule := []string{
				"PREROUTING", "-p", "tcp",
				"-d", vip, "--dport", strconv.Itoa(k.APIPort),
				"-j", target, targetOption, targetValue,
			}

			var err error
			switch op {
			case iptablesCommandAppend:
				err = k.appendIPTablesRule(iptablesBin, vip, rule)
			case iptablesCommandDelete:
				k.log.Infof("Deleting iptables rule to redirect %s", vip)
				err = runIPTables(iptablesBin, iptablesCommandDelete, rule)
			default:
				err = fmt.Errorf("unsupported iptables operation %q", op)
			}
			if err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (k *Keepalived) appendIPTablesRule(iptablesBin, vip string, rule []string) error {
	// iptables -C exits with 0 if the rule exists and 1 if it doesn't.
	// Exit code 1 also covers unspecified errors; in that case the following -A is
	// expected to fail and report it.
	// More details in DIAGNOSTICS in iptables(8).
	err := runIPTables(iptablesBin, iptablesCommandCheck, rule)
	exitErr, isExitErr := errors.AsType[*exec.ExitError](err)
	switch {
	case err == nil:
		k.log.Infof("iptables rule to redirect %s already exists", vip)
		return nil
	case isExitErr && exitErr.ExitCode() == 1:
		k.log.Infof("Adding iptables rule to redirect %s", vip)
		return runIPTables(iptablesBin, iptablesCommandAppend, rule)
	default:
		return err
	}
}

func runIPTables(iptablesBin, op string, rule []string) error {
	args := append([]string{"-t", "nat", op}, rule...)
	output, err := exec.Command(iptablesBin, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to execute %s %s: %w, output: %s", filepath.Base(iptablesBin), strings.Join(args, " "), err, output)
	}
	return nil
}

// proxyTarget returns the iptables target, its option and the option's value
// used to send VIP traffic to the userspace proxy.
// REDIRECT drops packets from interfaces without an address, such as Calico's veths.
func (k *Keepalived) proxyTarget(vip net.IP) (target, option, value string) {
	port := strconv.Itoa(k.Config.UserSpaceProxyPort)
	// Validate that the VIP and the proxy are both IPv4 or both the same address family.
	// DNAT only rewrites the destination address in the existing packet, therefore for two
	// different address families, the packet needs REDIRECT instead.
	if addr := net.ParseIP(k.Address); addr != nil && vip != nil && (addr.To4() == nil) == (vip.To4() == nil) {
		return "DNAT", "--to-destination", net.JoinHostPort(k.Address, port)
	}
	return "REDIRECT", "--to-port", port
}

func (k *Keepalived) watchReconcilerUpdatesKeepalived(ctx context.Context, templ *template.Template) {
	// Wait for the supervisor to start keepalived before
	// watching for endpoint changes
	process := k.supervisor.GetProcess()
	for i := 0; process == nil; i++ {
		if i > 3 {
			k.log.Error("Failed to start keepalived, supervisor process is nil")
			return
		}
		k.log.Info("Waiting for keepalived to start")
		select {
		case <-ctx.Done():
			k.log.WithError(context.Cause(ctx)).Info("Stopped waiting for keepalived to start")
			return
		case <-time.After(5 * time.Second):
		}
		process = k.supervisor.GetProcess()
	}

	k.log.Info("Started watching cplb-reconciler updates")
	for range k.updateCh {
		k.keepalivedConfig.RealServers = k.reconciler.GetIPs()
		k.log.Infof("Got cplb-reconciler update: %s", k.keepalivedConfig.RealServers)
		if err := k.generateTemplate(templ, k.virtualServersFilePath); err != nil {
			k.log.WithError(err).Error("Failed to generate keepalived template")
			continue
		}

		process := k.supervisor.GetProcess()
		if err := process.Signal(syscall.SIGHUP); err != nil {
			k.log.WithError(err).Error("Failed to send SIGHUP to keepalived")
		}
	}
	k.log.Info("Stopped watching cplb-reconciler updates")
}

// escapeSingleQuotes escapes single quotes in a string for use in the keepalived
// template.
func escapeSingleQuotes(s string) string {
	str := strings.ReplaceAll(s, `\'`, `'`)
	return strings.ReplaceAll(str, `'`, `\'`)
}

func (k *Keepalived) getTemplate(path string, defaultTempl string, name string) (*template.Template, error) {
	templ := defaultTempl
	if path != "" {
		content, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("failed to read config template from %s: %w", path, err)
		}
		templ = string(content)
	}
	return template.New(name).Parse(templ)
}

// keepalivedConfig contains all the information required by the
// KeepalivedConfigTemplate.
type keepalivedConfig struct {
	VRRPInstances    []k0sAPI.VRRPInstance
	VirtualServers   []k0sAPI.VirtualServer
	RealServers      []string
	APIServerPort    int
	IPVSLoadBalancer bool
	K0sBin           string
	RunDir           string
}

const dummyLinkName = "dummyvip0"
