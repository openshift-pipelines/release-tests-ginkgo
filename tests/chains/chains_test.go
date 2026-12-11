package chains_test

import (
	"fmt"
	"os"
	"strings"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck // dot import is idiomatic for Ginkgo
	. "github.com/onsi/gomega"    //nolint:revive,staticcheck // dot import is idiomatic for Gomega

	occmd "github.com/openshift-pipelines/release-tests-ginkgo/pkg/oc"
	"github.com/openshift-pipelines/release-tests-ginkgo/pkg/operator"
)

var oc = occmd.OC{}

// requireChainsEnv fails the spec when any environment variable the image and
// attestation chains tests depend on is unset. It reports every required
// variable in one message (and which are missing) instead of skipping silently,
// so a misconfigured run is visible rather than a green skip.
// Only variable names are logged, never their values (the docker config holds
// registry credentials).
func requireChainsEnv() {
	required := []string{"CHAINS_REPOSITORY", "CHAINS_DOCKER_CONFIG_JSON"}
	var missing []string
	for _, v := range required {
		if os.Getenv(v) == "" {
			missing = append(missing, v)
		}
	}
	if len(missing) > 0 {
		Fail(fmt.Sprintf(
			"chains image tests require these environment variables to be exported: %s\nmissing: %s",
			strings.Join(required, ", "), strings.Join(missing, ", ")))
	}
}

var _ = Describe("Tekton Chains: PIPELINES-27", Label("chains", "e2e"), func() {

	Describe("Using Tekton Chains to create and verify task run signatures: PIPELINES-27-TC01", Label("sanity", "taskrun"), Ordered, ContinueOnFailure, func() {
		BeforeAll(func() {
			// Update TektonConfig for taskrun signing
			operator.UpdateTektonConfigForChains("in-toto", "tekton", "", "false", "")
			DeferCleanup(operator.RestoreTektonConfigChains)

			// Store cosign public key
			err := operator.CreateFileWithCosignPubKey()
			Expect(err).NotTo(HaveOccurred(), "Failed to store cosign public key")
		})

		It("applies the task-output-image task and verifies taskrun signature", func() {
			oc.Apply("testdata/chains/task-output-image.yaml")

			err := operator.VerifySignature("taskrun")
			Expect(err).NotTo(HaveOccurred(), "Failed to verify taskrun signature")
		})
	})

	Describe("Using Tekton Chains to create and verify pipeline run signatures: PIPELINES-27-TC02", Label("sanity", "pipelinerun"), Ordered, ContinueOnFailure, func() {
		BeforeAll(func() {
			// Update TektonConfig for pipelinerun signing
			operator.UpdateTektonConfigForChains("in-toto", "tekton", "", "false", "")
			DeferCleanup(operator.RestoreTektonConfigChains)

			// Store cosign public key
			err := operator.CreateFileWithCosignPubKey()
			Expect(err).NotTo(HaveOccurred(), "Failed to store cosign public key")
		})

		It("applies the pipeline-output-image pipeline and verifies pipelinerun signature", func() {
			oc.Apply("testdata/chains/pipeline-output-image.yaml")

			err := operator.VerifySignature("pipelinerun")
			Expect(err).NotTo(HaveOccurred(), "Failed to verify pipelinerun signature")
		})
	})

	Describe("Using Tekton Chains to sign and verify image and provenance: PIPELINES-27-TC03", Label("image", "reuse-namespace-on-retry"), Ordered, ContinueOnFailure, func() {
		BeforeAll(func() {
			requireChainsEnv()

			// Update TektonConfig for image signing with OCI storage
			operator.UpdateTektonConfigForChains("in-toto", "oci", "oci", "true", os.Getenv("CHAINS_REPOSITORY"))
			DeferCleanup(operator.RestoreTektonConfigChains)

			// Store cosign public key
			err := operator.CreateFileWithCosignPubKey()
			Expect(err).NotTo(HaveOccurred(), "Failed to store cosign public key")

			// Create image registry credentials secret
			oc.CreateChainsImageRegistrySecret(os.Getenv("CHAINS_DOCKER_CONFIG_JSON"))
		})

		It("starts kaniko task and applies chain resources", func() {
			oc.Apply("testdata/pvc/chains-pvc.yaml")
			oc.Apply("testdata/chains/kaniko.yaml")
			operator.StartKanikoTask()
		})

		It("verifies image signature", func() {
			err := operator.VerifyImageSignature()
			Expect(err).NotTo(HaveOccurred(), "Failed to verify image signature")
		})

		It("checks attestation exists in transparency log", func() {
			err := operator.CheckAttestationExists()
			Expect(err).NotTo(HaveOccurred(), "Failed to find attestation")
		})

		It("verifies attestation", func() {
			err := operator.VerifyAttestation()
			Expect(err).NotTo(HaveOccurred(), "Failed to verify attestation")
		})
	})

	Describe("Using Tekton Chains with OCI 1.1 Referrers API (sigstore-bundle mode): PIPELINES-27-TC04", Label("sigstore-bundle", "image", "reuse-namespace-on-retry"), Ordered, ContinueOnFailure, func() {
		BeforeAll(func() {
			requireChainsEnv()

			// Update TektonConfig for OCI storage with sigstore-bundle encoding format
			operator.UpdateTektonConfigForChains("in-toto", "oci", "oci", "true", os.Getenv("CHAINS_REPOSITORY"), "sigstore-bundle")
			DeferCleanup(operator.RestoreTektonConfigChains)

			// Store cosign public key
			err := operator.CreateFileWithCosignPubKey()
			Expect(err).NotTo(HaveOccurred(), "Failed to store cosign public key")

			// Create image registry credentials secret
			oc.CreateChainsImageRegistrySecret(os.Getenv("CHAINS_DOCKER_CONFIG_JSON"))
		})

		It("starts kaniko task and applies chain resources", func() {
			oc.Apply("testdata/pvc/chains-pvc.yaml")
			oc.Apply("testdata/chains/kaniko.yaml")
			operator.StartKanikoTask()
		})

		It("verifies image signature via OCI referrers", func() {
			err := operator.VerifyImageSignature()
			Expect(err).NotTo(HaveOccurred(), "Failed to verify image signature in sigstore-bundle mode")
		})

		It("checks attestation exists in transparency log", func() {
			err := operator.CheckAttestationExists()
			Expect(err).NotTo(HaveOccurred(), "Failed to find attestation in transparency log")
		})

		It("verifies attestation via OCI referrers", func() {
			err := operator.VerifyAttestation()
			Expect(err).NotTo(HaveOccurred(), "Failed to verify attestation in sigstore-bundle mode")
		})
	})
})
