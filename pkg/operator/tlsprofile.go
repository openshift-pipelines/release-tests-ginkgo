package operator

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"

	"github.com/openshift-pipelines/release-tests-ginkgo/pkg/clients"
	"github.com/openshift-pipelines/release-tests-ginkgo/pkg/cmd"
	"github.com/openshift-pipelines/release-tests-ginkgo/pkg/config"
)

var apiServerGVR = schema.GroupVersionResource{
	Group:    "config.openshift.io",
	Version:  "v1",
	Resource: "apiservers",
}

// nginxDirectiveRE matches an active (non-comment) nginx directive line and
// captures the value after the directive name up to the terminating ';'.
// Values must stay on one line ([^;\n]+) so blocks like `server { ... }` do not
// swallow later directives such as ssl_protocols.
var nginxDirectiveRE = regexp.MustCompile(`(?m)^\s*([a-zA-Z0-9_]+)\s+([^;\n]+);`)

// GetClusterTLSProfileType reads the current tlsSecurityProfile type from
// APIServer/cluster. Returns "Intermediate" when no explicit profile is set
// (cluster default).
func GetClusterTLSProfileType(cs *clients.Clients) string {
	profile := GetClusterTLSSecurityProfile(cs)
	if profile == nil {
		return config.TLSProfileIntermediate
	}
	if t, ok := profile["type"].(string); ok && t != "" {
		return t
	}
	return config.TLSProfileIntermediate
}

// GetClusterTLSSecurityProfile returns the raw tlsSecurityProfile object from
// APIServer/cluster, or nil when the field is unset. Uses the dynamic client so
// unknown fields such as groups are preserved for restore.
func GetClusterTLSSecurityProfile(cs *clients.Clients) map[string]any {
	obj := getAPIServerUnstructured(cs)
	spec, _ := obj.Object["spec"].(map[string]any)
	if spec == nil {
		return nil
	}
	profile, _ := spec["tlsSecurityProfile"].(map[string]any)
	if profile == nil {
		return nil
	}
	// Deep copy via JSON so callers can mutate safely.
	raw, err := json.Marshal(profile)
	Expect(err).NotTo(HaveOccurred(), "marshal tlsSecurityProfile")
	var out map[string]any
	Expect(json.Unmarshal(raw, &out)).To(Succeed(), "unmarshal tlsSecurityProfile copy")
	return out
}

// RestoreClusterTLSSecurityProfile writes profile back to APIServer/cluster.
// A nil profile clears tlsSecurityProfile (cluster default).
func RestoreClusterTLSSecurityProfile(cs *clients.Clients, profile map[string]any) {
	Expect(patchAPIServerTLSSecurityProfile(cs, profile)).NotTo(HaveOccurred(),
		"failed to restore APIServer/cluster tlsSecurityProfile")
}

// PatchClusterTLSProfile patches APIServer/cluster to the given profileType
// ("Modern" or "Intermediate"). Any other value resets the profile to nil
// (cluster default).
func PatchClusterTLSProfile(cs *clients.Clients, profileType string) {
	Expect(TryPatchClusterTLSProfile(cs, profileType)).NotTo(HaveOccurred(),
		"failed to patch APIServer/cluster TLS profile to %q", profileType)
}

// TryPatchClusterTLSProfile is like PatchClusterTLSProfile but returns the API
// error so callers can Skip when a profile type is unsupported.
func TryPatchClusterTLSProfile(cs *clients.Clients, profileType string) error {
	// OpenShift requires the typed nested object whenever Type is set
	// (e.g. type=Intermediate without .intermediate is invalid). Sibling
	// profile fields are explicitly nulled so JSON merge-patch clears leftovers
	// when switching types.
	var profile map[string]any
	switch profileType {
	case config.TLSProfileModern:
		profile = tlsSecurityProfilePatch(config.TLSProfileModern, "modern", map[string]any{})
	case config.TLSProfileIntermediate:
		profile = tlsSecurityProfilePatch(config.TLSProfileIntermediate, "intermediate", map[string]any{})
	case config.TLSProfileOld:
		profile = tlsSecurityProfilePatch(config.TLSProfileOld, "old", map[string]any{})
	default:
		profile = nil
	}
	log.Printf("Patching APIServer/cluster TLS profile to %q", profileType)
	return patchAPIServerTLSSecurityProfile(cs, profile)
}

// intermediateCustomCiphers is the Intermediate Mozilla cipher list. Custom
// must ship a full, known-good cipher set because APIServer tlsSecurityProfile
// also reconfigures the control plane — a sparse Custom profile can break the
// cluster.
var intermediateCustomCiphers = []string{
	"TLS_AES_128_GCM_SHA256",
	"TLS_AES_256_GCM_SHA384",
	"TLS_CHACHA20_POLY1305_SHA256",
	"ECDHE-ECDSA-AES128-GCM-SHA256",
	"ECDHE-RSA-AES128-GCM-SHA256",
	"ECDHE-ECDSA-AES256-GCM-SHA384",
	"ECDHE-RSA-AES256-GCM-SHA384",
	"ECDHE-ECDSA-CHACHA20-POLY1305",
	"ECDHE-RSA-CHACHA20-POLY1305",
}

// TryPatchClusterCustomTLSProfileWithGroups sets a Custom TLS profile with the
// given OpenShift API TLSGroup names. Custom is required because Intermediate
// and Modern share the same default groups and cannot prove real propagation.
// Returns the API error when Custom/groups are rejected (feature gate / version).
//
// On clusters that prune unknown fields (pre-TLSGroupPreferences), the patch can
// succeed while dropping groups. That leaves Custom with an empty groups list,
// which OpenShift docs warn can break control-plane TLS. Callers must verify
// with ClusterCustomTLSGroupsPersisted and call
// RestoreClusterTLSSecurityProfile (or PatchClusterTLSProfile Intermediate)
// before Skip when groups did not persist.
func TryPatchClusterCustomTLSProfileWithGroups(cs *clients.Clients, groups []string) error {
	custom := map[string]any{
		"minTLSVersion": "VersionTLS12",
		"ciphers":       append([]string(nil), intermediateCustomCiphers...),
		"groups":        groups,
	}
	profile := tlsSecurityProfilePatch(config.TLSProfileCustom, "custom", custom)
	log.Printf("Patching APIServer/cluster to Custom TLS profile with groups %v", groups)
	return patchAPIServerTLSSecurityProfile(cs, profile)
}

// ClusterCustomTLSGroups returns the groups list currently stored under
// APIServer/cluster .spec.tlsSecurityProfile.custom.groups (empty when unset
// or when the cluster API drops the field).
func ClusterCustomTLSGroups(cs *clients.Clients) []string {
	profile := GetClusterTLSSecurityProfile(cs)
	return CustomTLSGroupsFromProfile(profile)
}

// CustomTLSGroupsFromProfile extracts custom.groups from a tlsSecurityProfile
// object map.
func CustomTLSGroupsFromProfile(profile map[string]any) []string {
	if profile == nil {
		return nil
	}
	custom, _ := profile["custom"].(map[string]any)
	if custom == nil {
		return nil
	}
	switch raw := custom["groups"].(type) {
	case []any:
		out := make([]string, 0, len(raw))
		for _, v := range raw {
			if s, ok := v.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return append([]string(nil), raw...)
	default:
		return nil
	}
}

// ClusterCustomTLSGroupsPersisted reports whether APIServer/cluster retained
// every requested Custom TLS group after a patch. This is the authoritative
// capability check: OCP versions before groups GA (and builds without
// TLSGroupPreferences) silently drop the field instead of rejecting the patch.
func ClusterCustomTLSGroupsPersisted(cs *clients.Clients, want []string) bool {
	have := ClusterCustomTLSGroups(cs)
	if len(want) == 0 {
		return len(have) == 0
	}
	set := make(map[string]bool, len(have))
	for _, g := range have {
		set[g] = true
	}
	for _, g := range want {
		if !set[g] {
			log.Printf("Custom TLS groups not persisted: want %v, have %v", want, have)
			return false
		}
	}
	return true
}

// TLSGroupsAPIHint returns a short operator-facing note about when Custom
// groups are expected (OCP 5.0+ / TLSGroupPreferences). Used in Skip messages.
func TLSGroupsAPIHint() string {
	return "Custom TLS groups require APIServer tlsSecurityProfile.custom.groups (TLSGroupPreferences; typically OCP 5.0+)"
}

// tlsSecurityProfilePatch builds a merge-patch body for tlsSecurityProfile with
// exactly one typed nested object set and the others cleared.
func tlsSecurityProfilePatch(profileType, activeField string, activeValue map[string]any) map[string]any {
	profile := map[string]any{
		"type":         profileType,
		"old":          nil,
		"intermediate": nil,
		"modern":       nil,
		"custom":       nil,
	}
	profile[activeField] = activeValue
	return profile
}

// IsTLSProfileUnsupportedError reports whether err means the requested TLS
// profile type/fields are not supported by this cluster (as opposed to auth,
// connectivity, or unrelated server failures).
func IsTLSProfileUnsupportedError(err error) bool {
	if err == nil {
		return false
	}
	if apierrors.IsInvalid(err) || apierrors.IsBadRequest(err) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{
		"unsupported",
		"unknown",
		"invalid value",
		"not allowed",
		"feature gate",
		"tlssecurityprofile",
		"strict decoding",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

// ModernTLSProfileSupported returns true when the cluster version is at least
// 4.17 (Modern was added in OCP 4.17).
func ModernTLSProfileSupported(version string) bool {
	major, minor, ok := parseMajorMinor(version)
	if !ok {
		return false
	}
	if major > 4 {
		return true
	}
	return major == 4 && minor >= 17
}

func parseMajorMinor(version string) (major, minor int, ok bool) {
	version = strings.TrimSpace(version)
	if version == "" {
		return 0, 0, false
	}
	parts := strings.Split(version, ".")
	if len(parts) < 2 {
		return 0, 0, false
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return major, minor, true
}

func getAPIServerUnstructured(cs *clients.Clients) *unstructured.Unstructured {
	dyn, err := dynamic.NewForConfig(cs.KubeConfig)
	Expect(err).NotTo(HaveOccurred(), "create dynamic client")
	obj, err := dyn.Resource(apiServerGVR).Get(context.TODO(), "cluster", metav1.GetOptions{})
	Expect(err).NotTo(HaveOccurred(), "get APIServer/cluster")
	return obj
}

func patchAPIServerTLSSecurityProfile(cs *clients.Clients, profile map[string]any) error {
	patch := map[string]any{
		"spec": map[string]any{
			"tlsSecurityProfile": profile,
		},
	}
	patchBytes, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	dyn, err := dynamic.NewForConfig(cs.KubeConfig)
	if err != nil {
		return err
	}
	_, err = dyn.Resource(apiServerGVR).Patch(
		context.TODO(), "cluster",
		types.MergePatchType, patchBytes,
		metav1.PatchOptions{})
	return err
}

// AssertDeploymentHasEnvVar polls a Deployment until all containers carry the
// env var envName=expectedValue, or the APITimeout is reached.
func AssertDeploymentHasEnvVar(cs *clients.Clients, ns, deploymentName, envName, expectedValue string) {
	err := wait.PollUntilContextTimeout(cs.Ctx, config.APIRetry, config.APITimeout, true,
		func(context.Context) (bool, error) {
			deployment, err := cs.KubeClient.Kube.AppsV1().Deployments(ns).Get(
				context.TODO(), deploymentName, metav1.GetOptions{})
			if err != nil {
				log.Printf("Waiting for deployment %s: %v", deploymentName, err)
				return false, nil
			}
			for _, container := range deployment.Spec.Template.Spec.Containers {
				found := false
				for _, env := range container.Env {
					if env.Name == envName {
						if env.Value == expectedValue {
							found = true
						} else {
							log.Printf("Deployment %s container %s: %s=%s (want %s)",
								deploymentName, container.Name, envName, env.Value, expectedValue)
							return false, nil
						}
					}
				}
				if !found {
					log.Printf("Deployment %s container %s: env var %s not yet present",
						deploymentName, container.Name, envName)
					return false, nil
				}
			}
			log.Printf("Deployment %s: confirmed %s=%s on all containers", deploymentName, envName, expectedValue)
			return true, nil
		})
	Expect(err).NotTo(HaveOccurred(),
		"deployment %s/%s does not have %s=%s after waiting",
		ns, deploymentName, envName, expectedValue)
}

// AssertDeploymentEnvVarHasExactTokens polls until every container's envName value
// splits (comma-separated) into a token set that contains every required token as
// a complete name. Substring matches such as X25519 inside X25519MLKEM768 do not
// satisfy a required X25519 token.
func AssertDeploymentEnvVarHasExactTokens(cs *clients.Clients, ns, deploymentName, envName string, required []string) {
	err := wait.PollUntilContextTimeout(cs.Ctx, config.APIRetry, config.APITimeout, true,
		func(context.Context) (bool, error) {
			deployment, getErr := cs.KubeClient.Kube.AppsV1().Deployments(ns).Get(
				context.TODO(), deploymentName, metav1.GetOptions{})
			if getErr != nil {
				log.Printf("Waiting for deployment %s: %v", deploymentName, getErr)
				return false, nil
			}
			for _, container := range deployment.Spec.Template.Spec.Containers {
				found := false
				for _, env := range container.Env {
					if env.Name != envName {
						continue
					}
					found = true
					tokens := SplitCSVTokens(env.Value)
					missing := missingTokens(tokens, required)
					if len(missing) > 0 {
						log.Printf("Deployment %s container %s: %s=%q missing tokens %v",
							deploymentName, container.Name, envName, env.Value, missing)
						return false, nil
					}
				}
				if !found {
					log.Printf("Deployment %s container %s: env var %s not yet present",
						deploymentName, container.Name, envName)
					return false, nil
				}
			}
			log.Printf("Deployment %s: confirmed %s has tokens %v on all containers",
				deploymentName, envName, required)
			return true, nil
		})
	Expect(err).NotTo(HaveOccurred(),
		"deployment %s/%s env %s does not contain exact tokens %v after waiting",
		ns, deploymentName, envName, required)
}

// AssertDeploymentEnvVarHasNoTokens polls until every container's envName value
// is present and contains none of the forbidden complete tokens.
func AssertDeploymentEnvVarHasNoTokens(cs *clients.Clients, ns, deploymentName, envName string, forbidden []string) {
	err := wait.PollUntilContextTimeout(cs.Ctx, config.APIRetry, config.APITimeout, true,
		func(context.Context) (bool, error) {
			deployment, getErr := cs.KubeClient.Kube.AppsV1().Deployments(ns).Get(
				context.TODO(), deploymentName, metav1.GetOptions{})
			if getErr != nil {
				log.Printf("Waiting for deployment %s: %v", deploymentName, getErr)
				return false, nil
			}
			for _, container := range deployment.Spec.Template.Spec.Containers {
				found := false
				for _, env := range container.Env {
					if env.Name != envName {
						continue
					}
					found = true
					tokens := SplitCSVTokens(env.Value)
					if hit := firstPresentToken(tokens, forbidden); hit != "" {
						log.Printf("Deployment %s container %s: %s=%q still has forbidden token %q",
							deploymentName, container.Name, envName, env.Value, hit)
						return false, nil
					}
				}
				if !found {
					log.Printf("Deployment %s container %s: env var %s not yet present",
						deploymentName, container.Name, envName)
					return false, nil
				}
			}
			log.Printf("Deployment %s: confirmed %s has none of %v on all containers",
				deploymentName, envName, forbidden)
			return true, nil
		})
	Expect(err).NotTo(HaveOccurred(),
		"deployment %s/%s env %s still contains a forbidden token from %v (or is missing)",
		ns, deploymentName, envName, forbidden)
}

// AssertNginxConfigMapHasTLSProfile polls a ConfigMap that holds an nginx
// configuration and checks that the active ssl_protocols directive matches the
// expected TLS profile.
//
// Modern      → ssl_protocols tokens are exactly {TLSv1.3}
// Intermediate → ssl_protocols tokens include TLSv1.2 and TLSv1.3
func AssertNginxConfigMapHasTLSProfile(cs *clients.Clients, ns, configMapName, profileType string) {
	var required []string
	var exclusive bool
	switch profileType {
	case config.TLSProfileModern:
		required = []string{"TLSv1.3"}
		exclusive = true
	case config.TLSProfileIntermediate:
		required = []string{"TLSv1.2", "TLSv1.3"}
	case config.TLSProfileOld:
		required = []string{"TLSv1", "TLSv1.1", "TLSv1.2", "TLSv1.3"}
	default:
		required = []string{"TLSv1.2", "TLSv1.3"}
	}

	err := wait.PollUntilContextTimeout(cs.Ctx, config.APIRetry, config.APITimeout, true,
		func(context.Context) (bool, error) {
			value, ok := nginxConfigMapDirective(cs, ns, configMapName, config.NginxSSLProtocolsDirective)
			if !ok {
				return false, nil
			}
			tokens := SplitSpaceTokens(value)
			missing := missingTokens(tokens, required)
			if len(missing) > 0 {
				log.Printf("ConfigMap %s ssl_protocols=%q missing %v", configMapName, value, missing)
				return false, nil
			}
			if exclusive {
				for _, tok := range tokens {
					if !tokenSet(required)[tok] {
						log.Printf("ConfigMap %s ssl_protocols=%q has unexpected token %q", configMapName, value, tok)
						return false, nil
					}
				}
			}
			log.Printf("ConfigMap %s: ssl_protocols=%q matches profile %s", configMapName, value, profileType)
			return true, nil
		})
	Expect(err).NotTo(HaveOccurred(),
		"nginx ConfigMap %s/%s does not reflect TLS profile %s (required ssl_protocols: %v)",
		ns, configMapName, profileType, required)
}

// AssertNginxConfigMapHasECDHCurveTokens polls until the active ssl_ecdh_curve
// directive contains every required complete token (colon-separated).
func AssertNginxConfigMapHasECDHCurveTokens(cs *clients.Clients, ns, configMapName string, required []string) {
	err := wait.PollUntilContextTimeout(cs.Ctx, config.APIRetry, config.APITimeout, true,
		func(context.Context) (bool, error) {
			value, ok := nginxConfigMapDirective(cs, ns, configMapName, config.NginxSSLECDHCurveDirective)
			if !ok {
				return false, nil
			}
			tokens := SplitColonTokens(value)
			missing := missingTokens(tokens, required)
			if len(missing) > 0 {
				log.Printf("ConfigMap %s ssl_ecdh_curve=%q missing %v", configMapName, value, missing)
				return false, nil
			}
			log.Printf("ConfigMap %s: ssl_ecdh_curve=%q has tokens %v", configMapName, value, required)
			return true, nil
		})
	Expect(err).NotTo(HaveOccurred(),
		"nginx ConfigMap %s/%s ssl_ecdh_curve does not contain exact tokens %v",
		ns, configMapName, required)
}

// AssertNginxConfigMapHasNoECDHCurveTokens polls until ssl_ecdh_curve is present
// and contains none of the forbidden complete tokens.
func AssertNginxConfigMapHasNoECDHCurveTokens(cs *clients.Clients, ns, configMapName string, forbidden []string) {
	err := wait.PollUntilContextTimeout(cs.Ctx, config.APIRetry, config.APITimeout, true,
		func(context.Context) (bool, error) {
			value, ok := nginxConfigMapDirective(cs, ns, configMapName, config.NginxSSLECDHCurveDirective)
			if !ok {
				return false, nil
			}
			tokens := SplitColonTokens(value)
			if hit := firstPresentToken(tokens, forbidden); hit != "" {
				log.Printf("ConfigMap %s ssl_ecdh_curve=%q still has forbidden token %q", configMapName, value, hit)
				return false, nil
			}
			log.Printf("ConfigMap %s: ssl_ecdh_curve=%q has none of %v", configMapName, value, forbidden)
			return true, nil
		})
	Expect(err).NotTo(HaveOccurred(),
		"nginx ConfigMap %s/%s ssl_ecdh_curve still contains a forbidden token from %v",
		ns, configMapName, forbidden)
}

func nginxConfigMapDirective(cs *clients.Clients, ns, configMapName, directive string) (string, bool) {
	cm, err := cs.KubeClient.Kube.CoreV1().ConfigMaps(ns).Get(
		context.TODO(), configMapName, metav1.GetOptions{})
	if err != nil {
		log.Printf("Waiting for ConfigMap %s: %v", configMapName, err)
		return "", false
	}
	for key, value := range cm.Data {
		if dirValue, ok := ParseNginxDirective(value, directive); ok {
			log.Printf("ConfigMap %s key %q: found %s %q", configMapName, key, directive, dirValue)
			return dirValue, true
		}
	}
	log.Printf("Waiting for ConfigMap %s to contain active %s directive", configMapName, directive)
	return "", false
}

// ParseNginxDirective returns the value of the first active (non-comment)
// directive with the given name in nginxConf.
func ParseNginxDirective(nginxConf, directive string) (string, bool) {
	for _, match := range nginxDirectiveRE.FindAllStringSubmatch(nginxConf, -1) {
		if match[1] != directive {
			continue
		}
		return strings.TrimSpace(match[2]), true
	}
	return "", false
}

// SplitCSVTokens splits a comma-separated env value into trimmed tokens.
func SplitCSVTokens(value string) []string {
	return splitTokens(value, ",")
}

// SplitColonTokens splits a colon-separated nginx ssl_ecdh_curve value.
func SplitColonTokens(value string) []string {
	return splitTokens(value, ":")
}

// SplitSpaceTokens splits a space-separated nginx ssl_protocols value.
func SplitSpaceTokens(value string) []string {
	return splitTokens(value, " ")
}

func splitTokens(value, sep string) []string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	parts := strings.Split(value, sep)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		out = append(out, p)
	}
	return out
}

func tokenSet(tokens []string) map[string]bool {
	set := make(map[string]bool, len(tokens))
	for _, t := range tokens {
		set[t] = true
	}
	return set
}

func missingTokens(have, required []string) []string {
	set := tokenSet(have)
	var missing []string
	for _, r := range required {
		if !set[r] {
			missing = append(missing, r)
		}
	}
	return missing
}

func firstPresentToken(have, candidates []string) string {
	set := tokenSet(have)
	for _, c := range candidates {
		if set[c] {
			return c
		}
	}
	return ""
}

// FormatTLSProfileSummary is a small helper for logs.
func FormatTLSProfileSummary(profile map[string]any) string {
	if profile == nil {
		return "<nil>"
	}
	raw, err := json.Marshal(profile)
	if err != nil {
		return fmt.Sprintf("%v", profile)
	}
	return string(raw)
}

// DetectClusterFIPS reports whether Pipelines components on the cluster under
// test run in FIPS mode. Order:
//  1. FIPS_ENABLED env override (1/true/yes or 0/false/no)
//  2. /proc/sys/crypto/fips_enabled inside a running TargetNamespace pod
//  3. Fail closed (assume FIPS) when status cannot be determined — matches the
//     operator nginx safety net.
func DetectClusterFIPS(cs *clients.Clients, namespace string) bool {
	if v, ok := os.LookupEnv("FIPS_ENABLED"); ok {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "true", "yes":
			return true
		case "0", "false", "no":
			return false
		}
		log.Printf("FIPS_ENABLED=%q unparseable; treating as FIPS", v)
		return true
	}

	pods, err := cs.KubeClient.Kube.CoreV1().Pods(namespace).List(context.TODO(), metav1.ListOptions{
		FieldSelector: "status.phase=Running",
		Limit:         20,
	})
	if err != nil {
		log.Printf("DetectClusterFIPS: list pods in %s failed: %v; treating as FIPS", namespace, err)
		return true
	}
	for _, pod := range pods.Items {
		if len(pod.Spec.Containers) == 0 {
			continue
		}
		container := pod.Spec.Containers[0].Name
		result := cmd.RunIncreasedTimeout(20*time.Second,
			"oc", "--request-timeout=15s", "exec", "-n", namespace, pod.Name, "-c", container, "--",
			"/bin/sh", "-c", "cat /proc/sys/crypto/fips_enabled")
		out := strings.TrimSpace(result.Stdout())
		if result.ExitCode != 0 || result.Timeout {
			log.Printf("DetectClusterFIPS: exec %s/%s failed exit=%d timeout=%v stderr=%q",
				namespace, pod.Name, result.ExitCode, result.Timeout, result.Stderr())
			continue
		}
		switch out {
		case "1":
			log.Printf("DetectClusterFIPS: pod %s/%s reports fips_enabled=1", namespace, pod.Name)
			return true
		case "0":
			log.Printf("DetectClusterFIPS: pod %s/%s reports fips_enabled=0", namespace, pod.Name)
			return false
		default:
			log.Printf("DetectClusterFIPS: pod %s/%s unexpected fips_enabled=%q", namespace, pod.Name, out)
		}
	}
	log.Printf("DetectClusterFIPS: no readable fips_enabled in %s; treating as FIPS", namespace)
	return true
}
