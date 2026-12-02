package tektonkueue

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	pipelinev1 "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
	pipelinefake "github.com/tektoncd/pipeline/pkg/client/clientset/versioned/fake"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"knative.dev/pkg/apis"

	"github.com/openshift-pipelines/release-tests-ginkgo/pkg/clients"
)

func TestWorkerExecutionCountRejectsWrongRuns(t *testing.T) {
	for _, tc := range []struct {
		second string
		want   string
	}{
		{second: "quota-2"},
		{second: "quota-3", want: "quota-blocked"},
		{second: "quota-1", want: "appeared on both"},
	} {
		t.Run(tc.second, func(t *testing.T) {
			spokes := make([]Cluster, 0, 2)
			for i, name := range []string{"quota-1", tc.second} {
				run := &pipelinev1.PipelineRun{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "test"}}
				client := pipelinefake.NewSimpleClientset(run).TektonV1().PipelineRuns("test")
				spokes = append(spokes, Cluster{
					Name: []string{"first", "second"}[i], Clients: &clients.Clients{PipelineRunClient: client},
				})
			}
			environment := &Environment{Spokes: spokes}
			err := environment.waitForWorkerExecutionCount(t.Context(), []string{"quota-1", "quota-2", "quota-3"}, "quota-3", 2)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("waitForWorkerExecutionCount = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestFailedCompletionRejectsUnrelatedPipelineRunFailure(t *testing.T) {
	run := &pipelinev1.PipelineRun{ObjectMeta: metav1.ObjectMeta{Name: "run", Namespace: "test"}}
	run.Status.SetCondition(&apis.Condition{Type: apis.ConditionSucceeded, Status: corev1.ConditionFalse, Reason: "PipelineRunTimeout"})
	client := pipelinefake.NewSimpleClientset(run).TektonV1().PipelineRuns("test")
	workload := object("Workload", "workload", "test", nil)
	workload.Object["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Finished", "status": "True"}}}
	environment := &Environment{Namespace: "test", Hub: Cluster{Clients: &clients.Clients{
		PipelineRunClient: client, Dynamic: dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), workload),
	}}}
	spoke := Cluster{Name: "spoke", Clients: &clients.Clients{
		PipelineRunClient: pipelinefake.NewSimpleClientset().TektonV1().PipelineRuns("test"),
		Dynamic:           dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()),
	}}
	err := environment.waitForFailedCompletion(t.Context(), &lifecycleRun{run: run, execution: &execution{workloadName: "workload"}}, spoke)
	if err == nil || !strings.Contains(err.Error(), "terminated without reporting cancellation (PipelineRunTimeout:") {
		t.Fatalf("waitForFailedCompletion = %v, want the unrelated timeout rejected", err)
	}
}

func TestNewPipelineRunLeavesWebhookDefaultsUnset(t *testing.T) {
	environment := &Environment{Prefix: "test", Namespace: "test"}
	for _, test := range []struct {
		name        string
		prelabelled bool
		wantQueue   string
	}{
		{name: "defaulted"},
		{name: "prelabelled", prelabelled: true, wantQueue: "test-explicit"},
	} {
		t.Run(test.name, func(t *testing.T) {
			run, expectedQueue := environment.newPipelineRun(test.name, test.prelabelled, 90*time.Second)
			if run.Spec.ManagedBy != nil || run.Spec.Status != "" {
				t.Fatalf("newPipelineRun() set webhook-owned fields: managedBy=%v, status=%q", run.Spec.ManagedBy, run.Spec.Status)
			}
			queue, found := run.Labels[queueLabel]
			if test.wantQueue == "" && found {
				t.Fatalf("newPipelineRun() queue label = %q, want absent", queue)
			}
			if test.wantQueue != "" && (!found || queue != test.wantQueue) {
				t.Fatalf("newPipelineRun() queue label = %q, want %q", queue, test.wantQueue)
			}
			wantExpected := test.wantQueue
			if wantExpected == "" {
				wantExpected = environment.Prefix
			}
			if expectedQueue != wantExpected {
				t.Fatalf("newPipelineRun() expected queue = %q, want %q", expectedQueue, wantExpected)
			}
		})
	}
}

func TestValidateHubAdmission(t *testing.T) {
	managedBy := multiKueueController
	admitted := &pipelinev1.PipelineRun{
		ObjectMeta: metav1.ObjectMeta{Name: "test-run", Labels: map[string]string{queueLabel: "test-queue"}},
		Spec: pipelinev1.PipelineRunSpec{
			ManagedBy: &managedBy,
			Status:    pipelinev1.PipelineRunSpecStatusPending,
		},
	}
	tests := []struct {
		name    string
		mutate  func(*pipelinev1.PipelineRun)
		wantErr string
	}{
		{name: "admitted"},
		{name: "queue changed", mutate: func(run *pipelinev1.PipelineRun) { run.Labels[queueLabel] = "other" }, wantErr: "queue label"},
		{name: "managedBy missing", mutate: func(run *pipelinev1.PipelineRun) { run.Spec.ManagedBy = nil }, wantErr: "managedBy"},
		{name: "managedBy changed", mutate: func(run *pipelinev1.PipelineRun) { value := "other"; run.Spec.ManagedBy = &value }, wantErr: "managedBy"},
		{name: "status not pending", mutate: func(run *pipelinev1.PipelineRun) { run.Spec.Status = "" }, wantErr: "spec.status"},
	}
	environment := &Environment{Prefix: "test-queue"}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			run := admitted.DeepCopy()
			if test.mutate != nil {
				test.mutate(run)
			}
			err := environment.validateHubAdmission(run, environment.Prefix)
			if test.wantErr == "" && err != nil {
				t.Fatalf("validateHubAdmission() error = %v", err)
			}
			if test.wantErr != "" && (err == nil || !strings.Contains(err.Error(), test.wantErr)) {
				t.Fatalf("validateHubAdmission() error = %v, want containing %q", err, test.wantErr)
			}
		})
	}
}

func TestPipelineRunLogsReadsSelectedSpoke(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/namespaces/test-ns/pods":
			if got, want := r.URL.Query().Get("labelSelector"), "tekton.dev/pipelineRun=test-run"; got != want {
				t.Errorf("labelSelector = %q, want %q", got, want)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(corev1.PodList{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"},
				Items:    []corev1.Pod{{ObjectMeta: metav1.ObjectMeta{Name: "worker-pod"}}},
			})
		case "/api/v1/namespaces/test-ns/pods/worker-pod/log":
			if got, want := r.URL.Query().Get("container"), workloadLogContainer; got != want {
				t.Errorf("container = %q, want %q", got, want)
			}
			_, _ = w.Write([]byte(workloadLogMarker + "\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	kube, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatalf("create Kubernetes client: %v", err)
	}
	environment := &Environment{Namespace: "test-ns"}
	spoke := Cluster{
		Name: "spoke-1",
		Clients: &clients.Clients{
			KubeClient: &clients.KubeClient{Kube: kube},
		},
	}
	logs, err := environment.pipelineRunLogs(context.Background(), spoke, "test-run")
	if err != nil {
		t.Fatalf("pipelineRunLogs() error = %v", err)
	}
	if want := workloadLogMarker + "\n"; logs != want {
		t.Fatalf("pipelineRunLogs() = %q, want %q", logs, want)
	}
}
