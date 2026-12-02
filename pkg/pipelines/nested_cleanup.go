package pipelines

import (
	"context"
	"fmt"
	"slices"
	"time"

	v1 "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
	typed "github.com/tektoncd/pipeline/pkg/client/clientset/versioned/typed/pipeline/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apimachinery/pkg/watch"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"knative.dev/pkg/apis"
)

// QuiesceNestedPipelineRuns stops scheduling in the named roots and their
// controller-owned descendants, without relying on nested cancellation cascading.
func QuiesceNestedPipelineRuns(ctx context.Context, client typed.PipelineRunInterface, roots []string) ([]types.UID, error) {
	owned := make(map[types.UID]bool)
	var uids []types.UID
	for {
		list, err := client.List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, fmt.Errorf("list PipelineRun producers: %w", err)
		}
		before := len(uids)
		for _, run := range list.Items {
			owner := metav1.GetControllerOf(&run)
			root := owner == nil && before == 0 && slices.Contains(roots, run.Name)
			descendant := owner != nil && owner.Kind == "PipelineRun" && owned[owner.UID]
			if owned[run.UID] || (!root && !descendant) {
				continue
			}
			if err := quiesceNestedPipelineRun(ctx, client, &run); err != nil {
				return nil, fmt.Errorf("stop scheduling in PipelineRun %s/%s: %w", run.Namespace, run.Name, err)
			}
			owned[run.UID] = true
			uids = append(uids, run.UID)
		}
		// A producer may create more children before acknowledging cancellation.
		// List again only after the known producers have stopped scheduling.
		if len(uids) == before {
			return uids, nil
		}
	}
}

func quiesceNestedPipelineRun(ctx context.Context, client typed.PipelineRunInterface, run *v1.PipelineRun) error {
	stopped := func(current *v1.PipelineRun) bool {
		condition := current.Status.GetCondition(apis.ConditionSucceeded)
		// CouldntCancel acknowledges the immediate cancellation reconcile. Even
		// when a child kind cannot be canceled, this branch schedules no work.
		return current.IsDone() || (current.IsCancelled() && condition != nil &&
			condition.Reason == v1.PipelineRunReasonCouldntCancel.String())
	}
	if stopped(run) {
		return nil
	}
	if !run.IsCancelled() {
		patch := []byte(fmt.Sprintf(`{"metadata":{"uid":%q},"spec":{"status":%q}}`, run.UID, v1.PipelineRunSpecStatusCancelled))
		if _, err := client.Patch(ctx, run.Name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
			if apierrors.IsNotFound(err) {
				return nil
			}
			if !apierrors.IsInvalid(err) && !apierrors.IsBadRequest(err) && !apierrors.IsConflict(err) {
				return err
			}
			current, getErr := client.Get(ctx, run.Name, metav1.GetOptions{})
			if apierrors.IsNotFound(getErr) || (getErr == nil && current.UID == run.UID && stopped(current)) {
				return nil
			}
			return err
		}
	}
	return wait.PollUntilContextCancel(ctx, 500*time.Millisecond, true, func(ctx context.Context) (bool, error) {
		current, err := client.Get(ctx, run.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		return current.UID != run.UID || stopped(current), nil
	})
}

// CancelNestedTaskRuns stops active TaskRuns owned by the supplied PipelineRuns,
// which must have stopped scheduling. It preserves them for failure diagnosis.
func CancelNestedTaskRuns(ctx context.Context, client typed.TaskRunInterface, owners []types.UID) ([]types.UID, error) {
	owned := make(map[types.UID]bool, len(owners))
	for _, uid := range owners {
		owned[uid] = true
	}
	list, err := client.List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	var uids []types.UID
	seen := make(map[types.UID]bool)
	observe := func(run *v1.TaskRun) bool {
		owner := metav1.GetControllerOf(run)
		if owner == nil || owner.Kind != "PipelineRun" || !owned[owner.UID] {
			return false
		}
		if !seen[run.UID] {
			uids = append(uids, run.UID)
			seen[run.UID] = true
		}
		return true
	}
	pending := make(map[types.UID]string)
	for _, run := range list.Items {
		if observe(&run) && !run.IsDone() {
			pending[run.UID] = run.Name
		}
	}
	if len(pending) == 0 {
		return uids, nil
	}
	stream, err := client.Watch(ctx, metav1.ListOptions{ResourceVersion: list.ResourceVersion})
	if err != nil {
		return nil, err
	}
	defer stream.Stop()
	cancel := func(uid types.UID, name string) error {
		patch := []byte(fmt.Sprintf(`{"metadata":{"uid":%q},"spec":{"status":%q}}`, uid, v1.TaskRunSpecStatusCancelled))
		if _, err := client.Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
			if apierrors.IsNotFound(err) {
				delete(pending, uid)
				return nil
			}
			if !apierrors.IsBadRequest(err) && !apierrors.IsInvalid(err) && !apierrors.IsConflict(err) {
				return err
			}
			current, getErr := client.Get(ctx, name, metav1.GetOptions{})
			if getErr != nil {
				return getErr
			}
			if current.UID == uid && current.IsDone() {
				delete(pending, uid)
				return nil
			}
			return err
		}
		return nil
	}
	for uid, name := range pending {
		if err := cancel(uid, name); err != nil {
			return nil, err
		}
	}
	for len(pending) != 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case event, open := <-stream.ResultChan():
			if !open {
				return nil, fmt.Errorf("taskrun cleanup watch closed before completion")
			}
			if event.Type == watch.Error {
				return nil, apierrors.FromObject(event.Object)
			}
			run, ok := event.Object.(*v1.TaskRun)
			if !ok || !observe(run) {
				continue
			}
			if event.Type == watch.Deleted || run.IsDone() {
				delete(pending, run.UID)
			} else if _, waiting := pending[run.UID]; !waiting {
				pending[run.UID] = run.Name
				if err := cancel(run.UID, run.Name); err != nil {
					return nil, err
				}
			}
		}
	}
	return uids, nil
}

// WaitNestedPodsStopped observes terminal or deleted Pods owned by the supplied
// TaskRuns after they have stopped creating Pods. It never deletes resources
// retained for debugging.
func WaitNestedPodsStopped(ctx context.Context, client coreclient.PodInterface, tasks []types.UID) error {
	owned := make(map[types.UID]bool, len(tasks))
	for _, uid := range tasks {
		owned[uid] = true
	}
	list, err := client.List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	pending := make(map[types.UID]bool)
	for _, pod := range list.Items {
		owner := metav1.GetControllerOf(&pod)
		if owner != nil && owner.Kind == "TaskRun" && owned[owner.UID] &&
			pod.Status.Phase != corev1.PodSucceeded && pod.Status.Phase != corev1.PodFailed {
			pending[pod.UID] = true
		}
	}
	if len(pending) == 0 {
		return nil
	}
	stream, err := client.Watch(ctx, metav1.ListOptions{ResourceVersion: list.ResourceVersion})
	if err != nil {
		return err
	}
	defer stream.Stop()
	for len(pending) != 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case event, open := <-stream.ResultChan():
			if !open {
				return fmt.Errorf("pod cleanup watch closed before completion")
			}
			if event.Type == watch.Error {
				return apierrors.FromObject(event.Object)
			}
			pod, ok := event.Object.(*corev1.Pod)
			if !ok {
				continue
			}
			owner := metav1.GetControllerOf(pod)
			if owner == nil || owner.Kind != "TaskRun" || !owned[owner.UID] {
				continue
			}
			if event.Type == watch.Deleted || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
				delete(pending, pod.UID)
			} else {
				pending[pod.UID] = true
			}
		}
	}
	return nil
}
