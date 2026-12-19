<!--
SPDX-FileCopyrightText: 2026 k0s authors
SPDX-License-Identifier: CC-BY-SA-4.0
-->

# Kubernetes AI conformance

k0s v1.37.2+k0s.1 is certified against the [Kubernetes AI Conformance][ai-conformance] requirements for Kubernetes v1.37.
This page is the evidence for that submission ([`v1.37/k0s`][submission]), one section per requirement.
The submission's `PRODUCT.yaml` links each requirement to its section here.

## How the evidence was collected

### Automated test suite

The upstream [AI Conformance test suite][suite] was run against a three-node k0s v1.37.2+k0s.1 cluster on Azure: one controller that also runs workloads, and two workers with one NVIDIA T4 GPU each.
Its cluster tests and their outcomes, as recorded in the suite's log (`e2e.log`):

| Test | Requirement | Outcome |
| --- | --- | --- |
| `TestSecureAcceleratorAccess` | [Secure accelerator access](#secure-accelerator-access) | Passed |
| `TestAcceleratorDriverRuntimeManagement` | [Driver runtime management](#driver-runtime-management) | Passed |
| `TestAcceleratorPerformanceMetrics` | [Accelerator metrics](#accelerator-metrics) | Passed |
| `TestAIServiceMetrics` | [AI service metrics](#ai-service-metrics) | Passed |
| `TestGatewayAPIInference` | [AI inference](#ai-inference) | Passed |
| `TestGangScheduling` | [Gang scheduling](#gang-scheduling) | Passed |
| `TestAcceleratorClusterAutoscaling` | [Cluster autoscaling](#cluster-autoscaling) | Skipped, see the section |
| `TestHPAAutoscaling` | [Pod autoscaling](#pod-autoscaling) | Passed |
| `TestWorkloadSandboxing` | [Workload sandboxing](#workload-sandboxing) | Passed |
| `TestRobustCRDControllerOperation` | [Robust controller](#robust-controller) | Passed |

The other tests in the suite are unit tests of the test harness and do not depend on the cluster.
The submitted files are in [`v1.37/k0s`][submission]: `e2e.log` is the full test log, and `junit.xml` and `results.json` carry the same results in machine-readable form.

The cluster setup, the pinned component versions and the exact suite command are in [Mirantis/cncf-conformance at tag `k0s-ai-v1.37`][pipeline].

### Demonstrations

GPU sharing has no test in the suite and is shown with a demonstration: the commands run and their output.
It was captured on k0s v1.35.3+k0s.0 (Kubernetes v1.35.3) on a two-node cluster on Azure with one NVIDIA T4 GPU worker.
The text of this requirement is the same in the v1.35, v1.36 and v1.37 checklists.

[ai-conformance]: https://github.com/cncf/k8s-ai-conformance
[submission]: https://github.com/cncf/k8s-ai-conformance/tree/main/v1.37/k0s
[suite]: https://github.com/kubernetes-sigs/ai-conformance/tree/9b080e0d157f4353e122dcf288a60a1f205c646b/test
[pipeline]: https://github.com/Mirantis/cncf-conformance/tree/k0s-ai-v1.37

## Requirements

### Accelerators

#### Driver runtime management

**Requirement:** The platform should support installation and management of accelerator drivers and runtime components.

**Status on k0s:** Implemented.

k0s supports NVIDIA driver and runtime management through the NVIDIA GPU Operator.
In the test run, GPU Operator v26.7.0 installed driver 595.91.07 on both GPU workers and configured the `nvidia` runtime in k0s's containerd through the `/etc/k0s/containerd.d/` drop-in directory.

Automated test: `TestAcceleratorDriverRuntimeManagement` passed.
It runs a Pod from a plain `ubuntu:22.04` image that requests one GPU, and checks that the container runtime injected the NVIDIA tools, that the driver works, and that its version matches the version the node advertises.

```text
=== RUN   TestAcceleratorDriverRuntimeManagement
    util_test.go:322: Auto-detected allocation mode: device-plugin
    driver_runtime_management_test.go:202: PASS: node k0s-gpu-1 advertises driver version "595.91.07" via node-metadata [nvidia.com/cuda.driver-version.full]
    driver_runtime_management_test.go:215: PASS: container runtime configuration and accelerator driver verified on node k0s-gpu-1 (observed driver=595.91.07; advertised via node-metadata: "595.91.07")
--- PASS: TestAcceleratorDriverRuntimeManagement (50.04s)
```

Further reading:

- [NVIDIA GPU Operator](https://docs.nvidia.com/datacenter/cloud-native/gpu-operator/latest/)
- [Using `nvidia-container-runtime` with k0s](https://docs.k0sproject.io/stable/runtime/#using-nvidia-container-runtime)

#### GPU sharing

**Requirement:** The platform should support mechanisms to share a single physical accelerator among multiple workloads.

**Status on k0s:** Implemented.

k0s supports GPU sharing through NVIDIA device plugin time-slicing.
On the demonstration cluster, a single Tesla T4 was reconfigured to advertise four schedulable `nvidia.com/gpu` replicas, and four GPU-requesting Pods ran concurrently on the same physical GPU.
T4 hardware does not support MIG, so time-slicing is the applicable sharing mechanism on this setup.

Minimal example:

```console
$ kubectl get node k0s-gpu-0 -o jsonpath='{.status.capacity.nvidia\.com/gpu}{"\n"}'
4

$ kubectl get pods -l app=shared-gpu -o wide
NAME           READY   STATUS    NODE
shared-gpu-1   1/1     Running   k0s-gpu-0
shared-gpu-2   1/1     Running   k0s-gpu-0
shared-gpu-3   1/1     Running   k0s-gpu-0
shared-gpu-4   1/1     Running   k0s-gpu-0

$ kubectl get node k0s-gpu-0 -o jsonpath='{.metadata.labels.nvidia\.com/gpu\.sharing-strategy}{"\n"}'
time-slicing
```

Further reading:

- [NVIDIA k8s-device-plugin](https://github.com/NVIDIA/k8s-device-plugin)
- [NVIDIA GPU Operator time-slicing documentation](https://docs.nvidia.com/datacenter/cloud-native/gpu-operator/latest/gpu-sharing.html)

#### Virtualized accelerator

**Requirement:** The platform should support virtualized accelerators where available.

**Status on k0s:** Not Implemented.

k0s does not ship a packaged vGPU integration.
Virtualized GPU support depends on NVIDIA vGPU licensing and hardware-specific enablement outside the scope of the k0s distribution.
Users can integrate upstream NVIDIA vGPU components on suitable infrastructure, but that path was not demonstrated in this submission.

Further reading:

- [NVIDIA vGPU documentation](https://docs.nvidia.com/grid/)
- [NVIDIA GPU Operator](https://docs.nvidia.com/datacenter/cloud-native/gpu-operator/latest/)

### Networking

#### AI inference

**Requirement:** A working Kubernetes Gateway API implementation must support inference traffic management.

**Status on k0s:** Implemented.

k0s supports the Gateway API and standard Gateway implementations.
In the test run, Gateway API v1.6.3 CRDs and agentgateway v1.7.0 were installed, with a `GatewayClass` whose Gateways get `ClusterIP` Services.

Automated test: `TestGatewayAPIInference` passed.
It deploys two inference backends behind a `Gateway` and an `HTTPRoute`, then checks that requests with the header `OpenAI-Project: ai-conformance-canary` all reach the canary backend and that other requests are split 70/30 between the two backends, within 5%.

```text
=== RUN   TestGatewayAPIInference
    gateway_api_inference_test.go:104: Using GatewayClass agentgateway-clusterip from -gateway-api-class
    gateway_api_inference_test.go:176: Gateway address: 10.97.113.57
    gateway_api_inference_test.go:188: Header-matched requests: map[model-v1:0 model-v2:20 other:0]
    gateway_api_inference_test.go:196: Weighted traffic split 70/30 within 5%: [map[model-v1:349 model-v2:151 other:0]]
--- PASS: TestGatewayAPIInference (81.98s)
```

Further reading:

- [Gateway API](https://gateway-api.sigs.k8s.io/)
- [agentgateway](https://agentgateway.dev/)

#### Advanced inference ingress

**Requirement:** The platform should support an implementation of the Gateway API Inference Extension for model-aware routing.

**Status on k0s:** Not Implemented.

k0s does not bundle a Gateway API Inference Extension implementation.
Gateway implementations that support the Inference Extension can be installed on k0s like any other Gateway API implementation, but that path was not demonstrated in this submission.

Further reading:

- [Gateway API Inference Extension](https://gateway-api-inference-extension.sigs.k8s.io/)

#### High performance networking

**Requirement:** If high performance pod-to-pod communication is needed, the platform should expose specialized network resources, preferably through DRA.

**Status on k0s:** Not Implemented.

k0s does not bundle RDMA, GPUDirect or multi-network components.
These depend on host hardware and drivers outside the distribution and were not demonstrated in this submission.

Further reading:

- [DRANET](https://github.com/kubernetes-sigs/dranet)

#### Disaggregated inference

**Requirement:** The platform should be able to install and run a disaggregated inference solution with separately scalable prefill and decode phases.

**Status on k0s:** Not Implemented.

k0s does not bundle a disaggregated inference stack.
Solutions such as llm-d or Dynamo can be installed on k0s as ordinary workloads, but that path was not demonstrated in this submission.

Further reading:

- [llm-d](https://llm-d.ai/)

### Scheduling and orchestration

#### Gang scheduling

**Requirement:** The platform must support all-or-nothing scheduling for distributed workloads.

**Status on k0s:** Implemented.

Automated test: `TestGangScheduling` passed with Kueue v0.18.2 as the gang scheduler.
The test submits a two-pod Job that fits and checks that both pods are bound together and complete, then submits a Job that cannot fit and checks that it stays suspended with zero bound pods for the whole observation window.

```text
=== RUN   TestGangScheduling
=== RUN   TestGangScheduling/PositiveGangScheduling
    gang_scheduling_test.go:215:   Pod pos-job-dmxvg: schedulerName=default-scheduler, nodeName=k0s-gpu-0, phase=Succeeded
    gang_scheduling_test.go:215:   Pod pos-job-gs8hv: schedulerName=default-scheduler, nodeName=k0s-gpu-1, phase=Succeeded
    gang_scheduling_test.go:219: Positive job pos-job completed with 2 pods verified
=== RUN   TestGangScheduling/NegativeGangScheduling
    gang_scheduling_test.go:257: Negative job neg-job successfully remained suspended or pending with 0 bound pods throughout the 30s verification window.
--- PASS: TestGangScheduling (45.66s)
```

Further reading:

- [Kueue](https://kueue.sigs.k8s.io/)

#### Cluster autoscaling

**Requirement:** The platform must support scaling accelerator-capable node groups through Kubernetes cluster autoscaling.

**Status on k0s:** Implemented.

k0s is a Kubernetes distribution and does not bundle its own autoscaler.
Instead, k0s works with the upstream Kubernetes Cluster Autoscaler and the infrastructure-specific provisioning layer behind the cluster, such as Azure VMSS, AWS Auto Scaling Groups, GCP Managed Instance Groups, or Cluster API.
Accelerator-aware scale-up is driven by pending Pods that request `nvidia.com/gpu` and by the GPU resources advertised through the NVIDIA device plugin.

The upstream suite's `TestAcceleratorClusterAutoscaling` skips itself unless it is given the label of an autoscaled accelerator node pool.
The test cluster has a fixed set of nodes and no such pool, so the test was skipped.

Reference configuration:

```shell
helm repo add autoscaler https://kubernetes.github.io/autoscaler
helm install cluster-autoscaler autoscaler/cluster-autoscaler \
  --namespace kube-system \
  --set cloudProvider=azure
```

Further reading:

- [Kubernetes Cluster Autoscaler](https://github.com/kubernetes/autoscaler/tree/master/cluster-autoscaler)
- [Cluster Autoscaler GPU support](https://github.com/kubernetes/autoscaler/tree/master/cluster-autoscaler#gpu-support)

#### Pod autoscaling

**Requirement:** Horizontal Pod Autoscaler must function correctly for Pods that use accelerators.

**Status on k0s:** Implemented.

In the test run, kube-prometheus-stack 91.9.0 scraped the workload and prometheus-adapter 5.3.0 served its metric through the `custom.metrics.k8s.io` API.

Automated test: `TestHPAAutoscaling` passed.
It runs a Deployment whose Pods each request one GPU and expose a custom per-Pod metric, and an `autoscaling/v2` HPA on that metric with a maximum of two replicas.
It checks that the HPA holds one replica while the metric is below target, scales to two GPU Pods when the metric rises, and returns to one when it falls.

```text
=== RUN   TestHPAAutoscaling
    hpa_autoscaling_test.go:144: HPA autoscaling test running with allocation mode device-plugin, metric "ai_conformance_hpa_queue_depth" (custom.metrics.k8s.io/v1beta1), maxReplicas 2
    hpa_autoscaling_test.go:937: PASS: Baseline established with Pod [hpa-workload-5c4b5f67c5-r44pk]
    hpa_autoscaling_test.go:987: PASS: HPA scaled up to 2 replicas; Pods [hpa-workload-5c4b5f67c5-8csv5 hpa-workload-5c4b5f67c5-r44pk] are Running and Ready
    hpa_autoscaling_test.go:1022: PASS: HPA scaled down to 1 replica ([hpa-workload-5c4b5f67c5-r44pk]), observed 2m17s after the metric was lowered (scale-down stabilization window 1m0s)
--- PASS: TestHPAAutoscaling (379.31s)
```

Further reading:

- [Horizontal Pod Autoscaling](https://kubernetes.io/docs/tasks/run-application/horizontal-pod-autoscale/)
- [prometheus-adapter](https://github.com/kubernetes-sigs/prometheus-adapter)

### Observability

#### Accelerator metrics

**Requirement:** The platform must expose fine-grained accelerator metrics through a standard, machine-readable endpoint.

**Status on k0s:** Implemented.

k0s supports accelerator metrics through NVIDIA DCGM Exporter, deployed by the GPU Operator.

Automated test: `TestAcceleratorPerformanceMetrics` passed.
It scrapes the DCGM Exporter's Prometheus endpoint and checks for per-GPU utilization and memory metrics, and for temperature, power and interconnect metrics.

```text
=== RUN   TestAcceleratorPerformanceMetrics
    accelerator_metrics_test.go:92: PASS: Metrics endpoint gpu-operator/nvidia-dcgm-exporter returned 20 metric samples
    accelerator_metrics_test.go:96: PASS: Found per-accelerator utilization metric(s): [DCGM_FI_DEV_GPU_UTIL] (1 samples)
    accelerator_metrics_test.go:100: PASS: Found per-accelerator memory metric(s): [DCGM_FI_DEV_FB_USED] (1 samples)
    accelerator_metrics_test.go:104: PASS (SHOULD): Found per-accelerator temperature metric (2 samples)
    accelerator_metrics_test.go:104: PASS (SHOULD): Found per-accelerator power metric (2 samples)
    accelerator_metrics_test.go:104: PASS (SHOULD): Found per-accelerator interconnect bandwidth metric (2 samples)
--- PASS: TestAcceleratorPerformanceMetrics (0.70s)
```

Further reading:

- [NVIDIA DCGM Exporter](https://docs.nvidia.com/datacenter/dcgm/latest/gpu-telemetry/dcgm-exporter.html)

#### AI service metrics

**Requirement:** The platform must discover and collect workload metrics in a standard format.

**Status on k0s:** Implemented.

k0s supports workload metrics collection through Prometheus Operator compatible monitoring stacks; the test run used kube-prometheus-stack 91.9.0.

Automated test: `TestAIServiceMetrics` passed.
It deploys a workload that exposes Prometheus metrics, has the monitoring system discover it through a `ServiceMonitor`, sends it 10 requests, and checks that the collected request count rises by exactly 10.

```text
=== RUN   TestAIServiceMetrics
    ai_service_metrics_test.go:137: Created scrape configuration ServiceMonitor ai-service-metrics-tjt9m/ai-metrics-stub
    ai_service_metrics_test.go:157: Sending 10 inference requests...
    ai_service_metrics_test.go:165:   request count: ok (10 = baseline 0 + 10)
    ai_service_metrics_test.go:165:   request latency histogram count: ok (10 = baseline 0 + 10)
    ai_service_metrics_test.go:165:   queue depth gauge: ok (0)
    ai_service_metrics_test.go:166: The monitoring system collected the workload's request count, latency and queue depth metrics
--- PASS: TestAIServiceMetrics (117.76s)
```

Further reading:

- [Prometheus Operator `ServiceMonitor`](https://prometheus-operator.dev/docs/developer/getting-started/#using-servicemonitors)
- [kube-prometheus-stack](https://github.com/prometheus-community/helm-charts/tree/main/charts/kube-prometheus-stack)

### Security

#### Secure accelerator access

**Requirement:** Accelerator access must be isolated so that only authorized workloads can use the device.

**Status on k0s:** Implemented.

Automated test: `TestSecureAcceleratorAccess` passed with the GPU Operator device plugin.
The test runs a probe in three shapes: a Pod that requests one `nvidia.com/gpu` and must see exactly one device, a Pod without a request that must see none, and a two-container Pod where only the requesting container may see the device.

```text
=== RUN   TestSecureAcceleratorAccess
    util_test.go:322: Auto-detected allocation mode: device-plugin
    util_test.go:967: PASS: prober sees exactly 1 accelerator device(s).
    util_test.go:967: PASS: prober sees exactly 0 accelerator device(s).
    util_test.go:967: PASS: authorized sees exactly 1 accelerator device(s).
    util_test.go:967: PASS: unauthorized sees exactly 0 accelerator device(s).
--- PASS: TestSecureAcceleratorAccess (121.47s)
```

Further reading:

- [Kubernetes device plugins](https://kubernetes.io/docs/concepts/extend-kubernetes/compute-storage-net/device-plugins/)
- [NVIDIA k8s-device-plugin](https://github.com/NVIDIA/k8s-device-plugin)

#### Workload sandboxing

**Requirement:** The platform should provide a mechanism to run workloads in a sandbox that isolates them from the host node kernel.

**Status on k0s:** Implemented.

k0s supports sandboxed workloads with gVisor as an additional containerd runtime.
In the test run, gVisor release 20261005.0 was installed on every node and enabled with a drop-in in `/etc/k0s/containerd.d/`, as described in the k0s runtime documentation, and a `gvisor` `RuntimeClass` mapped to the `runsc` handler.

Automated test: `TestWorkloadSandboxing` passed.
It runs a probe in a Pod with the `gvisor` `RuntimeClass` and the same probe in a plain Pod on the same node, and checks that the sandboxed Pod cannot see host processes, sees a different kernel, has no host filesystem mounts and has its own network namespace.

```text
=== RUN   TestWorkloadSandboxing
    workload_sandboxing_test.go:182: Found specified sandboxed RuntimeClass "gvisor" (handler: runsc)
    workload_sandboxing_test.go:113: Sandboxed pod sandboxed-probe-pod is Running on node k0s-gpu-0
=== RUN   TestWorkloadSandboxing/ProcessIsolation
    workload_sandboxing_test.go:141: PASS: Process isolation verified (visible PIDs: 3)
=== RUN   TestWorkloadSandboxing/KernelAndMemoryIsolation
    workload_sandboxing_test.go:154: PASS: Kernel and memory isolation boundary verified (kernel identity differs from host in: release, version, boot_id)
=== RUN   TestWorkloadSandboxing/FilesystemIsolation
    workload_sandboxing_test.go:161: PASS: Filesystem isolation boundary verified
=== RUN   TestWorkloadSandboxing/NetworkIsolation
    workload_sandboxing_test.go:168: PASS: Network namespace isolation verified (interfaces: lo eth0)
--- PASS: TestWorkloadSandboxing (52.39s)
```

Further reading:

- [Using gVisor with k0s](https://docs.k0sproject.io/stable/runtime/#using-gvisor)
- [gVisor](https://gvisor.dev/docs/)

### Operator

#### Robust controller

**Requirement:** The platform must be able to run at least one complex AI operator with CRDs and reliable reconciliation behavior.

**Status on k0s:** Implemented.

In the test run, Kubeflow Trainer 2.3.0 was installed with its default training runtimes.

Automated test: `TestRobustCRDControllerOperation` passed.
It checks that the operator's Pods are ready, its `TrainJob` CRD is established and its validating webhooks are configured, that the webhook rejects an invalid `TrainJob`, and that the controller reconciles a valid one to completion.

```text
=== RUN   TestRobustCRDControllerOperation
=== RUN   TestRobustCRDControllerOperation/OperatorPodsRunning
    crd_controller_test.go:136: PASS: 1 operator pod(s) are Ready in namespace kubeflow-system
=== RUN   TestRobustCRDControllerOperation/CRDRegistered
    crd_controller_test.go:140: PASS: CRD trainjobs.trainer.kubeflow.org is registered and Established
=== RUN   TestRobustCRDControllerOperation/WebhookOperational
    crd_controller_test.go:144: PASS: ValidatingWebhookConfiguration validator.trainer.kubeflow.org exists with 3 webhook(s)
=== RUN   TestRobustCRDControllerOperation/WebhookRejectsInvalidCR
    crd_controller_test.go:148: PASS: Webhook correctly rejected invalid CR: admission webhook "validator.trainjob.trainer.kubeflow.org" denied the request: spec.RuntimeRef: Invalid value: {"name":"does-not-exist-runtime","apiGroup":"trainer.kubeflow.org","kind":"ClusterTrainingRuntime"}: ClusterTrainingRuntime.trainer.kubeflow.org "does-not-exist-runtime" not found: specified clusterTrainingRuntime must be created before the TrainJob is created
=== RUN   TestRobustCRDControllerOperation/ControllerReconcilesCR
    crd_controller_test.go:388:   CR condition: type=Complete, status=True, reason=AllJobsCompleted
    crd_controller_test.go:152: PASS: Controller reconciled CR valid-cr
--- PASS: TestRobustCRDControllerOperation (168.85s)
```

Further reading:

- [Kubeflow Trainer](https://www.kubeflow.org/docs/components/trainer/)
