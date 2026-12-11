# TLS tests overview

Concise map of TLS-related e2e coverage in this repo.

## Central TLS consistency (cluster profile)

These two suites together cover SRVKP-11926 / central TLS: **propagation** + **on-the-wire** checks.

| Suite | File | Specs | Labels | Purpose |
|-------|------|------:|--------|---------|
| **PIPELINES-16** | [`tests/operator/tls_profile_test.go`](../tests/operator/tls_profile_test.go) | **6** | `tls-profile` | Patch `APIServer` TLS profile; assert operator injects env / nginx ConfigMap (min version, protocols, curves/groups). |
| **PIPELINES-40** | [`tests/tls/scan_test.go`](../tests/tls/scan_test.go) | **9** | `tls-scan`, `pqc` | Run tls-scanner Job; assert endpoints offer TLS 1.3 / ML-KEM (non-FIPS) and honor profile version/ciphers. |

### PIPELINES-16 breakdown (`tls_profile_test.go`)

| TC | Purpose |
|----|---------|
| TC01 | Intermediate → `WEBHOOK_TLS_MIN_VERSION` / `TLS_MIN_VERSION` = 1.2 on Go deployments |
| TC02 | Intermediate → nginx `ssl_protocols` TLSv1.2 + TLSv1.3 |
| TC03 | Intermediate → curve prefs in env + `ssl_ecdh_curve` (FIPS-aware) |
| TC04 | Custom distinct `groups` → Knative curve env (**Skip** if API drops `groups`) |
| TC05 | Custom `groups` → nginx `ssl_ecdh_curve` (depends on TC04) |
| TC06 | Modern → TLS 1.3 min version + exclusive nginx protocols (Skip if &lt; 4.17 / unsupported) |

Helpers: [`pkg/operator/tlsprofile.go`](../pkg/operator/tlsprofile.go), constants in [`pkg/config/config.go`](../pkg/config/config.go).

### PIPELINES-40 breakdown (`scan_test.go`)

| TC | Purpose |
|----|---------|
| TC01 | Cluster APIServer profile is PQC-capable (Default / Intermediate / Modern) |
| TC02–TC06 | Webhooks (pipelines, triggers, interceptors, PAC, operator-proxy) PQC-compliant |
| TC07 | Results API PQC (or Skip if `NO_PORTS`) |
| TC08 | Console plugin (nginx) PQC-compliant |
| TC09 | `tkn-cli-serve` edge-terminated (pod `NO_TLS`) |

Helpers: [`pkg/tlsscanner/`](../pkg/tlsscanner/).

**Run:**

```bash
ginkgo run --label-filter='tls-profile' --timeout=45m ./tests/operator/
ginkgo run --label-filter='tls-scan' --timeout=45m ./tests/tls/
```

---

## Other TLS-related suites (not central profile)

| Suite | File | Specs | Purpose |
|-------|------|------:|---------|
| **PIPELINES-07** | [`tests/metrics/mtls_test.go`](../tests/metrics/mtls_test.go) | 4 scenarios (many per-component specs) | Metrics **mTLS** via `enableMetricsMTLS` (ServiceMonitors, scrape, handshake). |
| **PIPELINES-05** | [`tests/triggers/eventlistener_test.go`](../tests/triggers/eventlistener_test.go) | **2** (TC07, TC16) | EventListener **user TLS** certs / routes. |
| **PIPELINES-18/19** | [`tests/operator/pre_upgrade_test.go`](../tests/operator/pre_upgrade_test.go), [`post_upgrade_test.go`](../tests/operator/post_upgrade_test.go) | **2** | EventListener TLS survives upgrade. |

---

## How the pieces fit

```
APIServer tlsSecurityProfile
        │
        ▼
 PIPELINES-16  ──►  env + nginx config correct?
        │
        ▼
 PIPELINES-40  ──►  endpoints negotiate correctly?
```

- **Propagation alone** does not prove handshake/ML-KEM.
- **Scanner alone** does not prove operator injection (esp. curves/groups).
- Default unset profile on OCP is **Intermediate**; Custom `groups` typically needs OCP 5.0+ (`TLSGroupPreferences`).
- Custom with empty/`groups` dropped must restore Intermediate before Skip — empty Custom groups can break control-plane TLS.
