package operator_test

import (
	"fmt"
	"log"

	. "github.com/onsi/ginkgo/v2"

	"github.com/openshift-pipelines/release-tests-ginkgo/pkg/config"
	"github.com/openshift-pipelines/release-tests-ginkgo/pkg/openshift"
	"github.com/openshift-pipelines/release-tests-ginkgo/pkg/operator"
	"github.com/openshift-pipelines/release-tests-ginkgo/pkg/store"
)

// knativeWebhookDeployments lists deployments that use the knative webhook library and
// therefore receive WEBHOOK_TLS_MIN_VERSION / WEBHOOK_TLS_CURVE_PREFERENCES when the
// cluster TLS profile changes.
var knativeWebhookDeployments = []string{
	config.PipelineWebhookName, // tekton-pipelines-webhook
	config.TriggerWebhookName,  // tekton-triggers-webhook
	config.PacWebhookName,      // pipelines-as-code-webhook
}

// tlsEnvDeployments lists non-knative Go deployments that receive TLS_MIN_VERSION /
// TLS_CURVE_PREFERENCES (without the WEBHOOK_ prefix) from the Tekton Operator.
//
// Deliberately excluded from both lists:
//   - tekton-operator-proxy-webhook (openshift-pipelines): reads APIServer TLS profile
//     at process startup and sets WEBHOOK_TLS_* via os.Setenv — runtime process env,
//     not a Deployment spec env var.
//   - tekton-operator-webhook (openshift-operators namespace): same runtime os.Setenv
//     mechanism; also lives in a different namespace.
var tlsEnvDeployments = []string{
	config.TriggersInterceptorsName, // tekton-triggers-core-interceptors
	config.ResultsAPIName,           // tekton-results-api
}

var _ = Describe("PIPELINES-16: Central TLS profile and group preference propagation",
	Serial, Ordered, ContinueOnFailure, Label("e2e", "operator", "admin", "tls-profile"), func() {

		var originalProfile map[string]any
		var clusterFIPS bool
		// customGroupsSupported is set by TC04 after a live API probe confirms
		// custom.groups persisted. TC05 depends on it so pre-OCP 5.0 clusters
		// Skip instead of timing out for 10 minutes.
		customGroupsSupported := false

		BeforeAll(func() {
			if openshift.IsHostedCluster() {
				Skip("Skipping TLS profile propagation tests: APIServer/cluster is immutable on HyperShift hosted clusters")
			}

			lastNamespace = config.TargetNamespace
			operator.EnsureTektonConfigStatusInstalled(
				sharedClients.TektonConfig(), store.GetCRNames())

			originalProfile = operator.GetClusterTLSSecurityProfile(sharedClients)
			log.Printf("Saved original cluster TLS profile: %s",
				operator.FormatTLSProfileSummary(originalProfile))

			clusterFIPS = operator.DetectClusterFIPS(sharedClients, config.TargetNamespace)
			log.Printf("Cluster FIPS detection for curve expectations: %v", clusterFIPS)

			DeferCleanup(func() {
				log.Printf("Restoring cluster TLS profile: %s",
					operator.FormatTLSProfileSummary(originalProfile))
				operator.RestoreClusterTLSSecurityProfile(sharedClients, originalProfile)
				operator.EnsureTektonConfigStatusInstalled(
					sharedClients.TektonConfig(), store.GetCRNames())
			})
		})

		// ── Intermediate profile: min version / protocols (existing coverage) ─

		It("PIPELINES-16-TC01: Intermediate profile propagates correct TLS env vars to all Go-based deployments",
			Label("tls-profile", "intermediate"), func() {

				operator.PatchClusterTLSProfile(sharedClients, config.TLSProfileIntermediate)
				operator.EnsureTektonConfigStatusInstalled(
					sharedClients.TektonConfig(), store.GetCRNames())

				for _, deployment := range knativeWebhookDeployments {
					log.Printf("Asserting %s has %s=%s",
						deployment, config.WebhookTLSMinVersionEnvVar, config.TLSVersionTLS12)
					operator.AssertDeploymentHasEnvVar(
						sharedClients,
						config.TargetNamespace,
						deployment,
						config.WebhookTLSMinVersionEnvVar,
						config.TLSVersionTLS12,
					)
				}
				for _, deployment := range tlsEnvDeployments {
					log.Printf("Asserting %s has %s=%s",
						deployment, config.TLSMinVersionEnvVar, config.TLSVersionTLS12)
					operator.AssertDeploymentHasEnvVar(
						sharedClients,
						config.TargetNamespace,
						deployment,
						config.TLSMinVersionEnvVar,
						config.TLSVersionTLS12,
					)
				}
			})

		It("PIPELINES-16-TC02: Intermediate profile propagates TLSv1.2+TLSv1.3 to nginx console plugin ConfigMap",
			Label("tls-profile", "intermediate", "nginx"), func() {

				operator.AssertNginxConfigMapHasTLSProfile(
					sharedClients,
					config.TargetNamespace,
					config.NginxConsolePluginConfigMap,
					config.TLSProfileIntermediate,
				)
			})

		It("PIPELINES-16-TC03: Intermediate profile propagates FIPS-aware curve preferences",
			Label("tls-profile", "intermediate", "curves"), func() {

				required := config.IntermediateNonFIPSKnativeCurves
				forbidden := []string{config.TLSCurveIANAP256, config.TLSCurveIANAP384}
				if clusterFIPS {
					required = config.IntermediateFIPSKnativeCurves
					forbidden = append(forbidden,
						config.TLSCurveX25519,
						config.TLSCurveX25519MLKEM768,
					)
				}

				for _, deployment := range knativeWebhookDeployments {
					operator.AssertDeploymentEnvVarHasExactTokens(
						sharedClients,
						config.TargetNamespace,
						deployment,
						config.WebhookTLSCurvePreferencesEnvVar,
						required,
					)
					operator.AssertDeploymentEnvVarHasNoTokens(
						sharedClients,
						config.TargetNamespace,
						deployment,
						config.WebhookTLSCurvePreferencesEnvVar,
						forbidden,
					)
				}
				for _, deployment := range tlsEnvDeployments {
					operator.AssertDeploymentEnvVarHasExactTokens(
						sharedClients,
						config.TargetNamespace,
						deployment,
						config.TLSCurvePreferencesEnvVar,
						required,
					)
					operator.AssertDeploymentEnvVarHasNoTokens(
						sharedClients,
						config.TargetNamespace,
						deployment,
						config.TLSCurvePreferencesEnvVar,
						forbidden,
					)
				}

				operator.AssertNginxConfigMapHasECDHCurveTokens(
					sharedClients,
					config.TargetNamespace,
					config.NginxConsolePluginConfigMap,
					required,
				)
				operator.AssertNginxConfigMapHasNoECDHCurveTokens(
					sharedClients,
					config.TargetNamespace,
					config.NginxConsolePluginConfigMap,
					forbidden,
				)
			})

		// ── Custom profile: distinct groups prove real propagation ───────────
		// Intermediate/Modern share the same default groups, so Custom is the
		// scenario that can distinguish API-driven injection from hardcoded defaults.

		It("PIPELINES-16-TC04: Custom profile distinct groups propagate as Knative curve names",
			Label("tls-profile", "custom", "curves"), func() {

				// Capability probe: do not gate on ClusterVersion alone. Pre-5.0
				// APIs often accept the Custom patch and silently drop groups.
				// Custom with empty groups reconfigures the control plane and can
				// break the cluster — restore Intermediate before Skip.
				if err := operator.TryPatchClusterCustomTLSProfileWithGroups(
					sharedClients, config.CustomTLSAPIGroups); err != nil {
					operator.PatchClusterTLSProfile(sharedClients, config.TLSProfileIntermediate)
					if operator.IsTLSProfileUnsupportedError(err) {
						Skip(fmt.Sprintf("%s: %v", operator.TLSGroupsAPIHint(), err))
					}
					Fail(fmt.Sprintf("failed to patch Custom TLS profile with groups: %v", err))
				}
				if !operator.ClusterCustomTLSGroupsPersisted(sharedClients, config.CustomTLSAPIGroups) {
					have := operator.ClusterCustomTLSGroups(sharedClients)
					operator.PatchClusterTLSProfile(sharedClients, config.TLSProfileIntermediate)
					Skip(fmt.Sprintf(
						"%s; patch succeeded but groups were not persisted (have %v); restored Intermediate",
						operator.TLSGroupsAPIHint(), have))
				}
				customGroupsSupported = true

				operator.EnsureTektonConfigStatusInstalled(
					sharedClients.TektonConfig(), store.GetCRNames())

				forbidden := []string{
					config.TLSCurveIANAP384,
					config.TLSCurveIANAP521,
					config.TLSCurveX25519,
					config.TLSCurveX25519MLKEM768,
					config.TLSCurveP256,
					config.TLSCurveP521,
				}

				for _, deployment := range knativeWebhookDeployments {
					operator.AssertDeploymentEnvVarHasExactTokens(
						sharedClients,
						config.TargetNamespace,
						deployment,
						config.WebhookTLSCurvePreferencesEnvVar,
						config.CustomTLSKnativeCurves,
					)
					operator.AssertDeploymentEnvVarHasNoTokens(
						sharedClients,
						config.TargetNamespace,
						deployment,
						config.WebhookTLSCurvePreferencesEnvVar,
						forbidden,
					)
				}
				for _, deployment := range tlsEnvDeployments {
					operator.AssertDeploymentEnvVarHasExactTokens(
						sharedClients,
						config.TargetNamespace,
						deployment,
						config.TLSCurvePreferencesEnvVar,
						config.CustomTLSKnativeCurves,
					)
					operator.AssertDeploymentEnvVarHasNoTokens(
						sharedClients,
						config.TargetNamespace,
						deployment,
						config.TLSCurvePreferencesEnvVar,
						forbidden,
					)
				}
			})

		It("PIPELINES-16-TC05: Custom profile distinct groups propagate to nginx ssl_ecdh_curve",
			Label("tls-profile", "custom", "nginx", "curves"), func() {

				if !customGroupsSupported {
					Skip(fmt.Sprintf(
						"%s; skipped because TC04 did not enable Custom groups",
						operator.TLSGroupsAPIHint()))
				}

				operator.AssertNginxConfigMapHasECDHCurveTokens(
					sharedClients,
					config.TargetNamespace,
					config.NginxConsolePluginConfigMap,
					config.CustomTLSNginxECDHCurves,
				)
				operator.AssertNginxConfigMapHasNoECDHCurveTokens(
					sharedClients,
					config.TargetNamespace,
					config.NginxConsolePluginConfigMap,
					[]string{
						config.TLSCurveIANAP384,
						config.TLSCurveIANAP521,
						config.TLSCurveX25519,
						config.TLSCurveX25519MLKEM768,
						config.TLSCurveP256,
						config.TLSCurveP521,
					},
				)
			})

		// ── Modern profile (OCP 4.17+) ───────────────────────────────────────

		It("PIPELINES-16-TC06: Modern profile propagates TLS 1.3 min version and exclusive nginx protocols",
			Label("tls-profile", "modern"), func() {

				version := openshift.GetOpenShiftVersion(sharedClients)
				if !operator.ModernTLSProfileSupported(version) {
					Skip(fmt.Sprintf(
						"Modern TLS profile requires OCP >= 4.17 (cluster version %q)", version))
				}

				if err := operator.TryPatchClusterTLSProfile(sharedClients, config.TLSProfileModern); err != nil {
					if operator.IsTLSProfileUnsupportedError(err) {
						Skip(fmt.Sprintf(
							"Modern TLS profile rejected by API on version %q: %v", version, err))
					}
					Fail(fmt.Sprintf("failed to patch Modern TLS profile: %v", err))
				}
				operator.EnsureTektonConfigStatusInstalled(
					sharedClients.TektonConfig(), store.GetCRNames())

				for _, deployment := range knativeWebhookDeployments {
					operator.AssertDeploymentHasEnvVar(
						sharedClients,
						config.TargetNamespace,
						deployment,
						config.WebhookTLSMinVersionEnvVar,
						config.TLSVersionTLS13,
					)
				}
				for _, deployment := range tlsEnvDeployments {
					operator.AssertDeploymentHasEnvVar(
						sharedClients,
						config.TargetNamespace,
						deployment,
						config.TLSMinVersionEnvVar,
						config.TLSVersionTLS13,
					)
				}
				operator.AssertNginxConfigMapHasTLSProfile(
					sharedClients,
					config.TargetNamespace,
					config.NginxConsolePluginConfigMap,
					config.TLSProfileModern,
				)
			})
	})
