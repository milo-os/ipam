# IPAM Kustomize Components

Each subdirectory is a standalone `kind: Component` kustomization. Overlays opt
in by listing the component under `components:`. Components are independent
and order-insensitive within an overlay (with a few documented exceptions).

| Component                | Purpose                                                                  |
|--------------------------|--------------------------------------------------------------------------|
| `namespace`              | Creates `ipam-system` namespace                                          |
| `api-registration`       | `APIService` for `v1alpha1.ipam.miloapis.com`                            |
| `cert-manager-ca`        | Namespaced CA `Issuer` + `Certificate` (overrides selfsigned default)    |
| `postgres`               | Bitnami PostgreSQL `HelmRelease` (the only supported storage backend)    |
| `observability`          | `ServiceMonitor` + `GrafanaDashboard` resources                          |
| `k6-performance-tests`   | k6 SA/RBAC + `TestRun` resources for the perf suite                      |
| `postgres-latency`       | Toxiproxy between IPAM and Postgres so a latency toxic can add round-trip cost (load test only; see `overlays/load-test`) |
| `service-catalog`        | `Service` + `ServiceConfiguration` registering IPAM (incl. IPClaim quota) on the Milo control plane |
| `service-catalog-public-ipv4` | `service-catalog` plus a per-project public IPv4 IPClaim limit; needs a Milo and service catalog that honour metric cost conditions |
| `service-catalog-staging` | Staging's IPAM prices, as billing `ServicePricing`s: an IPv4 fee per IP that contracts charge, and public IPv4 per address-hour held. Enabled on top of the catalog in staging only |

Order matters when:
- `cert-manager-ca` must precede the deployment so its CSI volume can mount.
