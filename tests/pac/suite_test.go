package pac_test

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck // dot import is idiomatic for Ginkgo
	. "github.com/onsi/gomega"    //nolint:revive,staticcheck // dot import is idiomatic for Gomega

	"github.com/openshift-pipelines/release-tests-ginkgo/pkg/clients"
	"github.com/openshift-pipelines/release-tests-ginkgo/pkg/config"
	"github.com/openshift-pipelines/release-tests-ginkgo/pkg/hooks"
)

// requireEnv fails the spec when any of the named environment variables is unset,
// reporting the full required set and which are missing in one message instead of
// failing on the first one. Only variable names are logged, never their values
// (these hold provider tokens and webhook secrets).
func requireEnv(provider string, vars ...string) {
	var missing []string
	for _, v := range vars {
		if os.Getenv(v) == "" {
			missing = append(missing, v)
		}
	}
	if len(missing) > 0 {
		Fail(fmt.Sprintf(
			"%s PAC tests require these environment variables to be exported: %s\nmissing: %s",
			provider, strings.Join(vars, ", "), strings.Join(missing, ", ")))
	}
}

// requireGitLabEnv gates the GitLab PAC specs. Both the broad "pac" label and the
// provider-specific "pac-gitlab" label select these specs, so a run configured for
// only the other provider must skip here rather than fail. GITLAB_TOKEN is the
// provider gate: when it is unset the GitLab provider is treated as not configured
// and the spec is skipped; when it is set the remaining variables the GitLab setup
// reads (pkg/pac/pac.go: InitGitLabClient and SetupGitLabProject) are mandatory and
// a partial configuration fails loudly.
func requireGitLabEnv() {
	if os.Getenv("GITLAB_TOKEN") == "" {
		reason := "GITLAB_TOKEN not set - skipping GitLab PAC tests"
		GinkgoWriter.Printf("SKIP reason: %s\n", reason)
		Skip(reason)
	}
	requireEnv("GitLab", "GITLAB_WEBHOOK_TOKEN", "GITLAB_GROUP_NAMESPACE", "GITLAB_PROJECT_ID")
}

// requireGitHubEnv gates the GitHub PAC specs. Both the broad "pac" label and the
// provider-specific "pac-github" label select these specs, so a run configured for
// only the other provider must skip here rather than fail. PAC_GITHUB_TOKEN is the
// only mandatory variable: PAC_GITHUB_ORG is optional (SetupGitHubProject creates
// the repository under the authenticated user when it is unset, see
// pkg/pac/pac-github.go) and PAC_GITHUB_WEBHOOK_TOKEN is generated when unset.
func requireGitHubEnv() {
	if os.Getenv("PAC_GITHUB_TOKEN") == "" {
		reason := "PAC_GITHUB_TOKEN not set - skipping GitHub PAC tests"
		GinkgoWriter.Printf("SKIP reason: %s\n", reason)
		Skip(reason)
	}
}

var sharedClients *clients.Clients

var lastNamespace string

func TestPAC(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "PAC Suite", Label("pac"))
}

// clientConfig holds the serialized configuration passed between parallel nodes.
type clientConfig struct {
	Kubeconfig      string `json:"kubeconfig"`
	Cluster         string `json:"cluster"`
	Context         string `json:"context"`
	TargetNamespace string `json:"targetNamespace"`
}

var _ = SynchronizedBeforeSuite(
	// Node 1 only: validate cluster connectivity and serialize config
	func() []byte {
		// Verify cluster is reachable by creating clients
		cs, err := clients.NewClientsWithContext(
			config.Flags.Kubeconfig,
			config.Flags.Cluster,
			config.Flags.Context,
			config.TargetNamespace,
		)
		Expect(err).NotTo(HaveOccurred(), "Failed to create Kubernetes clients on node 1")
		_ = cs // validation only on node 1

		cfg := clientConfig{
			Kubeconfig:      config.Flags.Kubeconfig,
			Cluster:         config.Flags.Cluster,
			Context:         config.Flags.Context,
			TargetNamespace: config.TargetNamespace,
		}
		data, err := json.Marshal(cfg)
		Expect(err).NotTo(HaveOccurred(), "Failed to serialize client config")
		return data
	},
	// All nodes: deserialize config and create node-local clients
	func(data []byte) {
		var cfg clientConfig
		Expect(json.Unmarshal(data, &cfg)).To(Succeed(), "Failed to deserialize client config")

		var err error
		sharedClients, err = clients.NewClientsWithContext(cfg.Kubeconfig, cfg.Cluster, cfg.Context, cfg.TargetNamespace)
		Expect(err).NotTo(HaveOccurred(), "Failed to create Kubernetes clients")
	},
)

var _ = hooks.AutoNamespacePerDescribe(&lastNamespace, func() *clients.Clients { return sharedClients })

var _ = AfterSuite(func() {
	hooks.CleanupNamespaces()
	_ = config.RemoveTempDir()
})
