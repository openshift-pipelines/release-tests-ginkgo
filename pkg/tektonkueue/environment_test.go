package tektonkueue

import (
	"context"
	"errors"
	"reflect"
	"testing"

	operatorv1alpha1 "github.com/tektoncd/operator/pkg/apis/operator/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/openshift-pipelines/release-tests-ginkgo/pkg/clients"
)

func TestCleanupStopsAtFailedBarrierAndRetriesRemainder(t *testing.T) {
	barrierErr := errors.New("cleanup barrier failed")
	environment := &Environment{}
	var order []int
	barrierAttempts := 0
	for i := 1; i <= 3; i++ {
		i := i
		environment.addCleanup(func(context.Context) error {
			order = append(order, i)
			if i == 2 {
				barrierAttempts++
				if barrierAttempts == 1 {
					return barrierErr
				}
			}
			return nil
		})
	}

	err := environment.Cleanup(context.Background())
	if !errors.Is(err, barrierErr) {
		t.Fatalf("Cleanup() error = %v, want %v", err, barrierErr)
	}
	if want := []int{3, 2}; !reflect.DeepEqual(order, want) {
		t.Fatalf("cleanup crossed failed barrier: order=%v, want %v", order, want)
	}
	if err := environment.Cleanup(context.Background()); err != nil {
		t.Fatalf("second Cleanup() = %v, want nil", err)
	}
	if want := []int{3, 2, 2, 1}; !reflect.DeepEqual(order, want) {
		t.Fatalf("cleanup retry order=%v, want %v", order, want)
	}
	if err := environment.Cleanup(context.Background()); err != nil {
		t.Fatalf("third Cleanup() = %v, want nil", err)
	}
	if !reflect.DeepEqual(order, []int{3, 2, 2, 1}) {
		t.Fatalf("third Cleanup() reran completed operations: %v", order)
	}
}

func TestEnsurePipelineRunIntegration(t *testing.T) {
	kueue := (&Environment{Prefix: "rtg-mk-test"}).requiredKueue()
	changed, err := ensurePipelineRunIntegration(kueue)
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 0 {
		t.Fatal("complete Kueue configuration unexpectedly changed")
	}

	delete(kueue.Object["spec"].(map[string]any)["config"].(map[string]any), "multiKueue")
	changed, err = ensurePipelineRunIntegration(kueue)
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 1 {
		t.Fatalf("changed paths = %v, want one missing integration", changed)
	}
	changed, err = ensurePipelineRunIntegration(kueue)
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 0 {
		t.Fatal("integration update was not idempotent")
	}
}

func TestScopedKubeconfig(t *testing.T) {
	data, err := scopedKubeconfig(&rest.Config{Host: "https://worker.example.test", BearerToken: "must-not-copy"}, "scoped-token", []byte("test-ca"))
	if err != nil {
		t.Fatal(err)
	}
	config, err := clientcmd.Load(data)
	if err != nil {
		t.Fatal(err)
	}
	if config.Clusters["worker"].Server != "https://worker.example.test" {
		t.Fatalf("server = %q", config.Clusters["worker"].Server)
	}
	if config.AuthInfos["worker"].Token != "scoped-token" {
		t.Fatalf("token = %q, want scoped token", config.AuthInfos["worker"].Token)
	}
	if string(config.Clusters["worker"].CertificateAuthorityData) != "test-ca" {
		t.Fatalf("CA = %q", config.Clusters["worker"].CertificateAuthorityData)
	}
}

func TestRestoreSchedulerFieldsPreservesConcurrentOptions(t *testing.T) {
	disabled := true
	original := &operatorv1alpha1.Scheduler{Disabled: &disabled, MultiClusterConfig: operatorv1alpha1.MultiClusterConfig{MultiClusterDisabled: true}}
	original.QueueName = "original"
	original.Options.ConfigMaps = map[string]corev1.ConfigMap{"existing": {}}

	installed := original.DeepCopy()
	enabled := false
	installed.Disabled = &enabled
	installed.MultiClusterDisabled = false
	installed.MultiClusterRole = operatorv1alpha1.MultiClusterRoleHub
	installed.QueueName = "rtg-mk-test"
	installed.MultiKueueOverride = true
	installed.Options.ConfigMaps["concurrent"] = corev1.ConfigMap{}

	if conflicts := restoreSchedulerFields(installed, original, operatorv1alpha1.MultiClusterRoleHub, "rtg-mk-test"); len(conflicts) != 0 {
		t.Fatalf("restoreSchedulerFields() conflicts = %v", conflicts)
	}
	if installed.Disabled == nil || !*installed.Disabled || !installed.MultiClusterDisabled || installed.MultiClusterRole != "" || installed.QueueName != "original" || installed.MultiKueueOverride {
		t.Fatalf("scheduler fields were not restored: %+v", installed)
	}
	if _, found := installed.Options.ConfigMaps["concurrent"]; !found {
		t.Fatal("concurrent scheduler options were overwritten")
	}

	installed.QueueName = "administrator-change"
	if conflicts := restoreSchedulerFields(installed, original, operatorv1alpha1.MultiClusterRoleHub, "rtg-mk-test"); len(conflicts) == 0 {
		t.Fatal("concurrent queueName change was overwritten")
	}
	if installed.QueueName != "administrator-change" {
		t.Fatalf("queueName = %q, want concurrent value", installed.QueueName)
	}
}

func TestWorkerRBACLimitsClusterWideAccessToReadOnly(t *testing.T) {
	readRole := workerReadClusterRole("test")
	for _, rule := range readRole.Rules {
		for _, verb := range rule.Verbs {
			if verb != "get" && verb != "list" && verb != "watch" {
				t.Fatalf("cluster-wide worker role grants destructive verb %q", verb)
			}
		}
	}
	for _, rule := range append(readRole.Rules, workerWriteRole("test").Rules...) {
		for _, resource := range rule.Resources {
			if rule.APIGroups[0] == "" || resource == "secrets" || resource == "pods" || resource == "taskruns" || resource == "taskruns/status" {
				t.Fatalf("worker RBAC grants unrelated resource %q in API group %q", resource, rule.APIGroups[0])
			}
		}
	}
}

func TestSpokeAPIPeersRestrictDestinations(t *testing.T) {
	environment := &Environment{Spokes: []Cluster{
		{Name: "spoke-1", Clients: &clients.Clients{KubeConfig: &rest.Config{Host: "https://192.0.2.10:443"}}},
		{Name: "spoke-2", Clients: &clients.Clients{KubeConfig: &rest.Config{Host: "https://[2001:db8::10]:6443"}}},
	}}
	peers, ports, err := environment.spokeAPIPeers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(peers) != 2 || len(ports) != 2 {
		t.Fatalf("peers=%v ports=%v, want two restricted peers and ports", peers, ports)
	}
	for _, peer := range peers {
		if peer.IPBlock == nil || (peer.IPBlock.CIDR != "192.0.2.10/32" && peer.IPBlock.CIDR != "2001:db8::10/128") {
			t.Fatalf("unexpected egress peer: %+v", peer)
		}
	}
}

func TestUpdateLocalQueueStopPolicy(t *testing.T) {
	environment := &Environment{Prefix: "rtg-mk-test", Namespace: "test"}
	queue := object("LocalQueue", environment.Prefix, environment.Namespace, map[string]any{"clusterQueue": environment.Prefix})
	queue.SetLabels(environment.ownedLabels())
	dynamicClient := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), queue)
	cluster := Cluster{Name: "spoke-1", Clients: &clients.Clients{Dynamic: dynamicClient}}

	policy := queueStopPolicyHoldAndDrain
	if err := environment.updateLocalQueueStopPolicy(context.Background(), cluster, &policy); err != nil {
		t.Fatal(err)
	}
	updated, err := dynamicClient.Resource(localQueueGVR).Namespace(environment.Namespace).Get(context.Background(), environment.Prefix, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got, found, _ := unstructured.NestedString(updated.Object, "spec", "stopPolicy"); !found || got != policy {
		t.Fatalf("stopPolicy = %q, found=%t, want %q", got, found, policy)
	}

	if err := environment.updateLocalQueueStopPolicy(context.Background(), cluster, nil); err != nil {
		t.Fatal(err)
	}
	updated, err = dynamicClient.Resource(localQueueGVR).Namespace(environment.Namespace).Get(context.Background(), environment.Prefix, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, found, _ := unstructured.NestedString(updated.Object, "spec", "stopPolicy"); found {
		t.Fatal("stopPolicy was not removed")
	}
}

func TestWaitForQueueActiveRejectsStaleAndUnknownConditions(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     string
		generation int64
		wantActive bool
	}{
		{name: "stale stopped", status: "False", generation: 1},
		{name: "unknown", status: "Unknown", generation: 2},
		{name: "stale active", status: "True", generation: 1, wantActive: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			environment := &Environment{Prefix: "queue", Namespace: "test"}
			queue := object("LocalQueue", environment.Prefix, environment.Namespace, nil)
			queue.SetGeneration(2)
			queue.Object["status"] = map[string]any{"conditions": []any{map[string]any{
				"type": "Active", "status": tc.status, "observedGeneration": tc.generation,
			}}}
			dynamicClient := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), queue)
			cluster := Cluster{Name: "spoke", Clients: &clients.Clients{Dynamic: dynamicClient}}
			ctx, cancel := context.WithCancel(t.Context())
			cancel() // Poll once without waiting if the condition is rightly rejected.
			if err := environment.waitForQueueActive(ctx, cluster, tc.wantActive); !errors.Is(err, context.Canceled) {
				t.Fatalf("waitForQueueActive = %v, want context cancellation", err)
			}
		})
	}
}

func TestQueueCleanupContinuesAfterStoppedQueueDisappears(t *testing.T) {
	environment := &Environment{Prefix: "queue", Namespace: "test"}
	queue := object("LocalQueue", environment.Prefix, environment.Namespace, map[string]any{"clusterQueue": "test"})
	queue.SetLabels(environment.ownedLabels())
	queue.SetGeneration(1)
	queue.Object["status"] = map[string]any{"conditions": []any{map[string]any{
		"type": "Active", "status": "False", "reason": "Stopped", "observedGeneration": int64(1),
	}}}
	dynamicClient := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), queue)
	cluster := Cluster{Name: "spoke", Clients: &clients.Clients{Dynamic: dynamicClient}}
	cleaned := false
	environment.addCleanup(func(context.Context) error {
		cleaned = true
		return nil
	})
	if _, err := environment.stopLocalQueue(t.Context(), cluster, queueStopPolicyHold); err != nil {
		t.Fatal(err)
	}
	if err := dynamicClient.Resource(localQueueGVR).Namespace(environment.Namespace).Delete(t.Context(), environment.Prefix, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := environment.Cleanup(t.Context()); err != nil || !cleaned {
		t.Fatalf("cleanup error = %v, earlier cleanup ran = %t", err, cleaned)
	}
}

func TestEnvironmentRejectsDuplicateClusters(t *testing.T) {
	cluster := func(name string) Cluster {
		return Cluster{Name: name, Clients: &clients.Clients{KubeConfig: &rest.Config{Host: "https://same.example.test"}}}
	}
	environment := NewEnvironment(cluster("hub"), []Cluster{cluster("spoke-1")}, "rtg-mk-test")
	if err := environment.validate(); err == nil {
		t.Fatal("validate() accepted duplicate API servers")
	}
}
