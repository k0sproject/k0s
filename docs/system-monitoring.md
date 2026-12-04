<!--
SPDX-FileCopyrightText: 2022 k0s authors
SPDX-License-Identifier: CC-BY-SA-4.0
-->

# System components monitoring

Controller nodes [are isolated](architecture/index.md#control-plane) by default, which thus means that a cluster user cannot schedule workloads onto controller nodes.

k0s provides a mechanism to expose system components for monitoring. System component metrics can give a better look into what is happening inside them. Metrics are particularly useful for building dashboards and alerts.
You can read more about metrics for Kubernetes system components in the [Kubernetes documentation](https://kubernetes.io/docs/concepts/cluster-administration/system-metrics/).

**Note:** the mechanism is an opt-in feature, you can enable it on installation:

```shell
sudo k0s install controller --enable-metrics-scraper
```

Once enabled, a new set of objects will appear in the cluster:

```shell
❯ ~ kubectl get all -n k0s-system
NAME                                   READY   STATUS    RESTARTS   AGE
pod/k0s-pushgateway-6c5d8c54cf-bh8sb   1/1     Running   0          43h

NAME                      TYPE        CLUSTER-IP      EXTERNAL-IP   PORT(S)    AGE
service/k0s-pushgateway   ClusterIP   10.100.11.116   <none>        9091/TCP   43h

NAME                              READY   UP-TO-DATE   AVAILABLE   AGE
deployment.apps/k0s-pushgateway   1/1     1            1           43h

NAME                                         DESIRED   CURRENT   READY   AGE
replicaset.apps/k0s-pushgateway-6c5d8c54cf   1         1         1       43h
```

That's not enough to start scraping these additional metrics. For [Prometheus
Operator](https://prometheus-operator.dev/) based solutions, you can create a
`ServiceMonitor` for it like this:

```yaml
apiVersion: monitoring.coreos.com/v1
kind: ServiceMonitor
metadata:
  name: k0s
  namespace: k0s-system
spec:
  endpoints:
  - port: http
    honorLabels: true 
  selector:
    matchLabels:
      app: k0s-observability
      component: pushgateway
      k0s.k0sproject.io/stack: metrics
```

## Alerts and dashboards based on `up`

Prometheus doesn't scrape kube-scheduler, kube-controller-manager and etcd
itself, so there is no `up` series for them. Rules and dashboards based on `up`,
such as `KubeSchedulerDown`, `KubeControllerManagerDown`, `etcdMembersDown` and
`TargetDown` from [kube-prometheus-stack], don't work as intended.

The following rules record `up` for these jobs from the pushes in the
pushgateway. The value is obtained differently than the `up` of a scrape, but has
nearly the same meaning, and it carries the same name and labels. Existing
alerts and dashboards work without changes.

- The targets are the controllers that are current etcd members. k0s runs
  kube-scheduler and kube-controller-manager on every controller, unless they
  are disabled with `--disable-components`.
- `up` is 1 for a job on a controller if the pushgateway holds a push for it.
  k0s pushes every 30 seconds, grouped by `job` and `instance` (the controller's
  hostname). The pushgateway drops a group after its TTL.
- `up` is 0 for a job on a controller if the pushgateway holds no push for it.
  This includes failures on the way from k0s to the pushgateway, just as the
  `up` of a scrape includes the way from Prometheus to the target.

These rules take the list of controllers from the members of the etcd cluster
that k0s manages. Clusters that use kine or an external etcd cluster have no such
list, so alerts and dashboards based on `up` still don't work there.

```yaml
apiVersion: monitoring.coreos.com/v1
kind: PrometheusRule
metadata:
  name: k0s-control-plane
  namespace: k0s-system
spec:
  groups:
  - name: k0s-control-plane
    rules:
    # Controllers that are current etcd members. The current reports win; the
    # last report is used only for members nobody reports now. [365d] only has
    # to be longer than Prometheus' retention.
    - record: instance:k0s_controller_expected:group
      expr: |
        group by (instance) (
          group by (instance, server_id) (max_over_time(etcd_server_id{namespace="k0s-system", job="etcd"}[365d]))
          and on (server_id)
          label_replace(
            (
              max by (Remote) (etcd_network_known_peers{namespace="k0s-system", job="etcd"})
              or max by (Remote) (last_over_time(etcd_network_known_peers{namespace="k0s-system", job="etcd"}[365d]))
            ) == 1,
            "server_id", "$1", "Remote", "(.*)"
          )
        )
    # 1 for the pushed (job, instance) pairs, 0 for the controllers without a push.
    # The labels are copied from the pushed series.
    - record: up
      expr: |
        group without (pod) (push_time_seconds{namespace="k0s-system", job=~"kube-scheduler|kube-controller-manager|etcd"})
        or
        (
          group without (instance, pod) (last_over_time(push_time_seconds{namespace="k0s-system", job="kube-scheduler"}[365d]))
          * on () group_right (job, namespace, service, endpoint, container)
          (instance:k0s_controller_expected:group unless on (instance) push_time_seconds{namespace="k0s-system", job="kube-scheduler"})
        ) * 0
        or
        (
          group without (instance, pod) (last_over_time(push_time_seconds{namespace="k0s-system", job="kube-controller-manager"}[365d]))
          * on () group_right (job, namespace, service, endpoint, container)
          (instance:k0s_controller_expected:group unless on (instance) push_time_seconds{namespace="k0s-system", job="kube-controller-manager"})
        ) * 0
        or
        (
          group without (instance, pod) (last_over_time(push_time_seconds{namespace="k0s-system", job="etcd"}[365d]))
          * on () group_right (job, namespace, service, endpoint, container)
          (instance:k0s_controller_expected:group unless on (instance) push_time_seconds{namespace="k0s-system", job="etcd"})
        ) * 0
```

## konnectivity-agent

The konnectivity-agent pods serve metrics on the port given in their
`prometheus.io/port` annotation. The pods declare no ports, so a `PodMonitor`
has to take the address from that annotation:

```yaml
apiVersion: monitoring.coreos.com/v1
kind: PodMonitor
metadata:
  name: konnectivity-agent
  namespace: k0s-system
spec:
  namespaceSelector:
    matchNames:
    - kube-system
  selector:
    matchLabels:
      k8s-app: konnectivity-agent
  podMetricsEndpoints:
  - path: /metrics
    relabelings:
    - sourceLabels: [__meta_kubernetes_pod_ip, __meta_kubernetes_pod_annotation_prometheus_io_port]
      regex: (.+);(.+)
      replacement: $1:$2
      targetLabel: __address__
```

Each agent holds a connection to the konnectivity-server on every controller.
Without it, the kube-apiserver on that controller can't reach the pods on that
worker (logs, exec, webhooks, aggregated APIs), while the kube-apiserver itself
still answers. The following alert, added to the `PrometheusRule` above, fires
when an agent has fewer connections than there are controllers:

```yaml
  - name: konnectivity
    rules:
    - alert: KonnectivityAgentNotConnectedToSomeServers
      annotations:
        summary: A konnectivity agent is not connected to every konnectivity server.
        description: >-
          The konnectivity agent {{ $labels.pod }} on {{ $labels.instance }} has
          {{ $value }} server connections, fewer than the controllers in the cluster.
      expr: |
        konnectivity_network_proxy_agent_open_server_connections{namespace="kube-system"}
          < scalar(count(instance:k0s_controller_expected:group))
      for: 15m
      labels:
        severity: warning
```

[kube-prometheus-stack]: https://github.com/prometheus-community/helm-charts/tree/main/charts/kube-prometheus-stack

## Jobs

The list of components which is scrapped by k0s:

- kube-scheduler
- kube-controller-manager
- etcd
- kine

**Note:** kube-apiserver metrics are not scrapped since they are accessible via `kubernetes` endpoint within the cluster.

## Architecture

![k0s metrics exposure architecture](img/pushgateway.png)

k0s uses a pushgateway with a TTL to make it possible to detect issues with the metrics delivery. The default TTL is 2 minutes.
