<!--
SPDX-FileCopyrightText: 2021 k0s authors
SPDX-License-Identifier: CC-BY-SA-4.0
-->

# Runtime

k0s supports any container runtime that implements the [CRI] specification.

k0s comes bundled with [containerd] as the default Container Runtime Interface (CRI) and [runc] as the default low-level runtime. In most cases they don't require any configuration changes. However, if custom configuration is needed, this page provides some examples.

![k0s_runtime](img/k0s_runtime.png)

[CRI]: https://github.com/kubernetes/cri-api
[containerd]: https://github.com/containerd/containerd
[runc]: https://github.com/opencontainers/runc

## containerd configuration

By default k0s manages the full containerd configuration. You have the option of fully overriding, and thus also managing, the configuration yourself.

### User managed containerd configuration

In the default k0s generated configuration there's a "magic" comment telling containerd it is managed by k0s:

```toml
# k0s_managed=true
```

If you wish to take over the configuration management, remove this line.

To make changes to the containerd configuration you must first generate a default containerd configuration, with the default values set to `/etc/k0s/containerd.toml`:

```shell
containerd config default > /etc/k0s/containerd.toml
```

`k0s` runs containerd with the following default values:

```shell
/var/lib/k0s/bin/containerd \
    --root=/var/lib/k0s/containerd \
    --state=/run/k0s/containerd \
    --address=/run/k0s/containerd.sock \
    --config=/etc/k0s/containerd.toml
```

Next, add the following default values to the configuration file:

```toml
version = 3
root = "/var/lib/k0s/containerd"
state = "/run/k0s/containerd"
...

[grpc]
  address = "/run/k0s/containerd.sock"
```

## k0s managed dynamic runtime configuration

As of 1.27.1, k0s allows dynamic configuration of containerd CRI runtimes. This
works by k0s creating a special directory in `/etc/k0s/containerd.d/`, where
users can place partial containerd configuration TOML files (i.e. files with a
`.toml` extension). k0s will automatically pick up these files and add them as containerd
configuration `imports`. When k0s sees changes in this directory, it will automatically reload containerd with the new configuration.

Starting with k0s 1.36, k0s uses containerd 2 which modifies the configuration
and all drop-in files must use the containerd v3 or v4 configuration format.
Either omit the `version` field entirely or set it to `version = 3` or `version
= 4`. Any file that sets `version = 2` or that references the legacy
`io.containerd.grpc.v1.cri` plugin path will cause k0s to exit with an error on
pre-flight checks.  If you have drop-in files from previous versions, update
them before restarting k0s.

Please note, that in order for drop-ins in `/etc/k0s/containerd.d` to take effect on running configuration, `/etc/k0s/containerd.toml` needs to be k0s managed.

If you change the first magic line (`# k0s_managed=true`) in the `/etc/k0s/containerd.toml` (by accident or on purpose), it automatically becomes "not k0s managed". To make it "k0s managed" again, remove `/etc/k0s/containerd.toml` and restart k0s service on the node, it'll be recreated by k0s.

### Examples

The following sections provide some examples of how to use k0s managed drop-in
configurations for common configuration tasks.

#### Configuring OCI registry mirrors

Say you host an internal registry mirror of Docker Hub as
`docker-mirror.internal.acme.corp`. Then you could use the following drop-in
configuration:

`/etc/k0s/containerd.d/cri-registry.toml`:

```toml
version = 3

[plugins."io.containerd.cri.v1.images".registry]
config_path = "/etc/k0s/containerd.d/certs.d"
```

Create the file `/etc/k0s/containerd.d/certs.d/docker.io/hosts.toml` with the following content:

```toml
# Always resolve tags against Docker Hub as the "server"
server = "https://registry-1.docker.io"

[host."https://docker-mirror.internal.acme.corp:5000"]
capabilities = ["pull", "resolve"]
# Trust the internal mirror's certificate. Paths will be resolved relative to
# the containing file's directory, e.g. the below path will be resolved to
# /etc/k0s/containerd.d/certs.d/docker.io/internal-mirror.crt
ca = "internal-mirror.crt"
# Or, alternatively, disable TLS verification, if you know what you're doing:
# skip_verify = true

# Use Google's public pull-through cache
[host."https://mirror.gcr.io"]
capabilities = ["pull", "resolve"]
```

For more details on how to configure registry hosts, please refer to the
[official containerd configuration][containerd-hosts].

[containerd-hosts]: https://github.com/containerd/containerd/blob/release/2.2/docs/hosts.md

#### Using gVisor

[gVisor](https://gvisor.dev/docs/) is an application kernel, written in Go, that implements a substantial portion of the Linux system call interface. It provides an additional layer of isolation between running applications and the host operating system.

1. Install the needed gVisor binaries into the host.

    ```shell
    (
      set -e
      ARCH=$(uname -m)
      URL=https://storage.googleapis.com/gvisor/releases/release/latest/${ARCH}
      wget ${URL}/runsc ${URL}/runsc.sha512 \
        ${URL}/containerd-shim-runsc-v1 ${URL}/containerd-shim-runsc-v1.sha512
      sha512sum -c runsc.sha512 \
        -c containerd-shim-runsc-v1.sha512
      rm -f *.sha512
      chmod a+rx runsc containerd-shim-runsc-v1
      sudo mv runsc containerd-shim-runsc-v1 /usr/local/bin
    )
    ```

    Refer to the [gVisor install docs](https://gvisor.dev/docs/user_guide/install/) for more information.

2. Prepare the config for `k0s` managed containerd, to utilize gVisor as additional runtime:

    ```shell
    cat <<EOF | sudo tee /etc/k0s/containerd.d/gvisor.toml
    version = 3

    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.runsc]
      runtime_type = "io.containerd.runsc.v1"
    EOF
    ```

3. Start and join the worker into the cluster, as normal:

    ```shell
    k0s worker $token
    ```

4. Register containerd to the Kubernetes side to make gVisor runtime usable for workloads (by default, containerd uses normal runc as the runtime):

    ```shell
    cat <<EOF | kubectl apply -f -
    apiVersion: node.k8s.io/v1
    kind: RuntimeClass
    metadata:
      name: gvisor
    handler: runsc
    EOF
    ```

    At this point, you can use gVisor runtime for your workloads:

    ```yaml
    apiVersion: v1
    kind: Pod
    metadata:
      name: nginx-gvisor
    spec:
      runtimeClassName: gvisor
      containers:
      - name: nginx
        image: nginx
    ```

5. (Optional) Verify that the created nginx pod is running under gVisor runtime:

    ```shell
    # kubectl exec nginx-gvisor -- dmesg | grep -i gvisor
    [    0.000000] Starting gVisor...
    ```

#### Using nvidia-container-runtime

First, deploy the NVIDIA GPU operator Helm chart with the following commands on top of your k0s cluster:

```shell
helm repo add nvidia https://helm.ngc.nvidia.com/nvidia
helm repo update
helm install nvidia-gpu-operator -n nvidia-gpu-operator \
  --create-namespace \
  --set operator.defaultRuntime=containerd \
  --set toolkit.env[0].name=CONTAINERD_CONFIG \
  --set toolkit.env[0].value=/etc/k0s/containerd.d/nvidia.toml \
  --set toolkit.env[1].name=CONTAINERD_SOCKET \
  --set toolkit.env[1].value=/run/k0s/containerd.sock \
  --set toolkit.env[2].name=CONTAINERD_RUNTIME_CLASS \
  --set toolkit.env[2].value=nvidia \
  nvidia/gpu-operator
```

With this Helm chart values, NVIDIA GPU operator will deploy both driver and toolkit to the GPU nodes and additionally will configure containerd with NVIDIA specific runtime.

**Note**: Detailed installation instructions can be found in the [official
NVIDIA GPU Operator documentation][install-nvidia-gpu-operator].

[install-nvidia-gpu-operator]: https://docs.nvidia.com/datacenter/cloud-native/gpu-operator/latest/getting-started.html

##### NVIDIA AI Cluster Runtime

NVIDIA AI Cluster Runtime (AICR) provides a training recipe for k0s with H200
GPUs on Ubuntu 24.04, currently in Preview. See NVIDIA's [k0s H200 setup
guide](https://docs.nvidia.com/aicr/integrator-guide/k-0-s-h-200-setup) for
prerequisites, deployment guidance, validation evidence, and known limitations.

The AICR recipe requires a preinstalled NVIDIA driver and manages the
configuration for k0s's bundled containerd. This differs from the GPU Operator
example above, which installs the driver through the operator. Follow the AICR
guide's configuration when using that recipe.

## AppArmor

[AppArmor] may [restrict][aa-restrict-unconfined] unprivileged unconfined
processes, as is the default on Ubuntu 25.04 and later. When enabled, the
kernel [doesn't allow][aa-change-profile] runc to switch from the `unconfined`
profile to the container's profile, but stacks the two instead. This has two
consequences:

* Processes in the `unconfined` profile get path-based profiles attached
  automatically when they execute a program. As `unconfined` remains part of the
  stack, the host's path-based profiles are attached to programs inside
  containers.
* Rules that refer to other processes by label name no longer match, since the
  new label is a stack of multiple profiles.

Keeping runc out of the `unconfined` profile avoids this. Therefore, on hosts
where AppArmor is [enabled][aa-enabled] and restricts unprivileged unconfined
processes, k0s manages two AppArmor profiles for containerd:

1. A profile that confines containerd itself, and thus its shims and runc, named
   `k0s-containerd` by default. The profile has the `unconfined` flag, so it
   grants everything that the `unconfined` profile grants, but it keeps
   containerd out of the `unconfined` profile itself. The profile's name can be
   changed via the `--containerd-apparmor-profile` CLI flag.
2. The default profile that containerd applies to regular containers, named
   `cri-containerd.apparmor.d`. It gets regenerated by k0s on containerd's
   behalf on k0s startup.

The `--containerd-apparmor-management` CLI flag changes this behavior. Valid
values are `auto` (the default), `host` and `none`. With `host`, k0s runs
containerd confined by the profile named by `--containerd-apparmor-profile`,
which has to be loaded already, and leaves `cri-containerd.apparmor.d` alone.
With `none`, k0s doesn't touch or use any AppArmor profiles.

Changes to either of the two flags or to the sysctl don't affect the AppArmor
labels of processes that are already running, including those of existing pods.
It is therefore advised to drain a node, reconfigure those settings, and then
reboot it.

Additional resources:

* [unprivileged_userns_restriction](https://gitlab.com/apparmor/apparmor/-/wikis/unprivileged_userns_restriction)
  (Entry in the AppArmor wiki)
* [Restricted unprivileged user namespaces are coming to Ubuntu 23.10](https://ubuntu.com/blog/ubuntu-23-10-restricted-unprivileged-user-namespaces)
* [Restrict unprivileged unconfined profile changes](https://discourse.ubuntu.com/t/understanding-apparmor-user-namespace-restriction/58007#p-148026-restrict-unprivileged-unconfined-profile-changes-6)
  (Part of the "Understanding AppArmor User Namespace Restriction" thread on
  Ubuntu's Discourse)
* [containerd#12886](https://github.com/containerd/containerd/issues/12886)
  (AppArmor: signal rule does not match stacked profile peer on kernel 6.17)
* [containerd#14485](https://github.com/containerd/containerd/issues/14485)
  (Default AppArmor profile denies signals inside a container when the label is
  stacked (`//&unconfined`, Ubuntu apparmor_restrict_unprivileged_unconfined=1))

[AppArmor]: https://www.apparmor.net
[aa-restrict-unconfined]:
    https://gitlab.com/apparmor/apparmor/-/wikis/unprivileged_unconfined_restriction
[aa-change-profile]: https://gitlab.com/apparmor/apparmor/-/wikis/unprivileged_unconfined_restriction#change_profile
[aa-enabled]: external-runtime-deps.md#containerd-and-apparmor

### Using AppArmor profiles in Kubernetes

Confining containerd and runc has some implications for containers that don't
run under the default profile, either because they're privileged or because they
[use an AppArmor profile type other than `RuntimeDefault`][k8s-securing-a-pod]:

* Privileged containers and containers using the `Unconfined` type run without a
  particular profile of their own. They inherit the label of runc. Their
  processes are therefore labeled using the name given via
  `--containerd-apparmor-profile` instead of `unconfined`.
* Profiles referred to via the `Localhost` type have to permit signals from the
  label that containerd and runc use, otherwise containers using those can't be
  stopped. Most distributions [provide][aa-abstractions] an `abstractions/base`
  file within the AppArmor parser's include directory (usually
  `/etc/apparmor.d`) which by default is included by most profiles. If
  `abstractions/base` includes the `abstractions/base.d` subdirectory, the rule
  can be added to all of those profiles at once. Create the file
  `abstractions/base.d/k0s-containerd` with the rule as its only content, using
  the name given via `--containerd-apparmor-profile`:

  ```text
  signal (receive) peer=k0s-containerd,
  ```

  Profiles that don't include `abstractions/base` need the rule added to them
  directly.

[k8s-securing-a-pod]: https://kubernetes.io/docs/tutorials/security/apparmor/#securing-a-pod
[aa-abstractions]: https://www.apparmor.net/profiles/profiles-abstractions/

## Using custom CRI runtimes

**Warning**: You can use your own CRI runtime with k0s (for example, `docker`). However, k0s will not start or manage the runtime, and configuration is solely your responsibility.

Use the option `--cri-socket` to run a k0s worker with a custom CRI runtime. The option takes input in the form of `<type>:<url>` (the only supported type is `remote`).

### Using Docker as the container runtime

As of Kubernetes 1.24, the use of Docker as a container runtime is [no longer
supported][dockershim deprecation] out of the box. However, Mirantis provides
[cri-dockerd], a shim that allows Docker to be controlled via CRI. It's [based
on the dockershim][future of dockershim] that was previously part of upstream
Kubernetes.

#### Configuration

In order to use Docker as the container runtime for k0s, the following steps
need to be taken:

1. Manually install required components.
  On each `k0s worker` and `k0s controller --enable-worker` node, both
  Docker Engine and cri-dockerd need to be installed manually. Follow the
  official [Docker Engine installation guide][install docker] and [cri-dockerd
  installation instructions][install cri-dockerd].

2. Configure and restart affected k0s nodes.
  Once installations are complete, the nodes needs to be restarted with the
  `--cri-socket` flag pointing to cri-dockerd's socket, which is typically
  located at `/var/run/cri-dockerd.sock`. For instance, the commands to start a
  node would be as follows:

      k0s worker --cri-socket=remote:unix:///var/run/cri-dockerd.sock

  or, respectively

  ```console
  k0s controller --enable-worker --cri-socket=remote:unix:///var/run/cri-dockerd.sock
  ```

  When running k0s [as a service](cli/k0s_install.md), consider reinstalling the
  service with the appropriate flags:

  ```console
  sudo k0s install --force worker --cri-socket=remote:unix:///var/run/cri-dockerd.sock
  ```

  or, respectively

  ```console
  sudo k0s install --force controller --enable-worker --cri-socket=remote:unix:///var/run/cri-dockerd.sock
  ```

In scenarios where Docker is managed via systemd, it is crucial that the
`cgroupDriver: systemd` setting is included in the Kubelet configuration. It can
be added to the `workerProfiles` section of the k0s configuration. An example of
how the k0s configuration might look:

```yaml
apiVersion: k0s.k0sproject.io/v1beta1
kind: ClusterConfig
metadata:
  name: k0s
spec:
  workerProfiles:
    - name: systemd-docker-cri
      values:
        cgroupDriver: systemd
```

Note that this is a cluster-wide configuration setting that must be added to
the k0s controller's configuration rather than directly to the workers, or to
the cluster configuration if using [dynamic configuration]. See the [worker
profiles] section of the documentation for more details. When starting workers,
both the `--profile=systemd-docker-cri` and `--cri-socket` flags are required.
The profile name, such as `systemd-docker-cri`, is flexible. Alternatively,
this setting can be applied to the `default` profile, which will apply to all
nodes started without a specific profile. In this case, the `--profile` flag is
not needed.

Please note that there are currently some [pitfalls around container
metrics][cadvisor-metrics] when using cri-dockerd.

[dockershim deprecation]: https://kubernetes.io/blog/2020/12/02/dockershim-faq/
[cri-dockerd]: https://github.com/Mirantis/cri-dockerd
[future of dockershim]: https://www.mirantis.com/blog/the-future-of-dockershim-is-cri-dockerd/
[install docker]: https://docs.docker.com/engine/install/
[install cri-dockerd]: https://github.com/Mirantis/cri-dockerd#using-cri-dockerd
[worker profiles]: worker-node-config.md#worker-profiles
[dynamic configuration]: dynamic-configuration.md
[cadvisor-metrics]: ./troubleshooting/troubleshooting.md#using-a-custom-container-runtime-and-missing-labels-in-prometheus-metrics

#### Verification

The successful configuration can be verified by executing the following command:

{% set kubelet_ver = k8s_version + '+k0s' -%}
{% set kubelet_ver_len = kubelet_ver | length -%}

```console
$ kubectl get nodes -o wide
NAME              STATUS   ROLES    AGE   {{{ 'VERSION'   | ljust(kubelet_ver_len) }}}   INTERNAL-IP     EXTERNAL-IP   OS-IMAGE             KERNEL-VERSION      CONTAINER-RUNTIME
docker-worker-0   Ready    <none>   15m   {{{ kubelet_ver | ljust(kubelet_ver_len) }}}   172.27.77.155   <none>        Ubuntu 22.04.3 LTS   5.15.0-82-generic   docker://24.0.7
```

On the worker nodes, the Kubernetes containers should be listed as regular
Docker containers:

```console
$ docker ps --format "table {{.ID}}\t{{.Names}}\t{{.State}}\t{{.Status}}"
CONTAINER ID   NAMES                                                                                                   STATE     STATUS
9167a937af28   k8s_konnectivity-agent_konnectivity-agent-9rnj7_kube-system_430027b4-75c3-487c-b94d-efeb7204616d_1      running   Up 14 minutes
b6978162a05d   k8s_metrics-server_metrics-server-7556957bb7-wfg8k_kube-system_5f642105-78c8-450a-bfd2-2021b680b932_1   running   Up 14 minutes
d576abe86c92   k8s_coredns_coredns-85df575cdb-vmdq5_kube-system_6f26626e-d241-4f15-889a-bcae20d04e2c_1                 running   Up 14 minutes
8f268b180c59   k8s_kube-proxy_kube-proxy-2x6jz_kube-system_34a7a8ba-e15d-4968-8a02-f5c0cb3c8361_1                      running   Up 14 minutes
ed0a665ec28e   k8s_POD_konnectivity-agent-9rnj7_kube-system_430027b4-75c3-487c-b94d-efeb7204616d_0                     running   Up 14 minutes
a9861a7beab5   k8s_POD_metrics-server-7556957bb7-wfg8k_kube-system_5f642105-78c8-450a-bfd2-2021b680b932_0              running   Up 14 minutes
898befa4840e   k8s_POD_kube-router-fftkt_kube-system_940ad783-055e-4fce-8ce1-093ca01625b9_0                            running   Up 14 minutes
e80dabc23ce7   k8s_POD_kube-proxy-2x6jz_kube-system_34a7a8ba-e15d-4968-8a02-f5c0cb3c8361_0                             running   Up 14 minutes
430a784b1bdd   k8s_POD_coredns-85df575cdb-vmdq5_kube-system_6f26626e-d241-4f15-889a-bcae20d04e2c_0                     running   Up 14 minutes
```
