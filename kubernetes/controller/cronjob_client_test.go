package controller

import (
	"context"
	"errors"

	batchv1 "k8s.io/api/batch/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"

	conf "github.com/kretto-io/kretto/config"
	kube "github.com/kretto-io/kretto/kubernetes"
)

// errCronJobClientNotImplemented — the collector does not need the other client.Client methods.
var errCronJobClientNotImplemented = errors.New("cronJobListClient: not implemented")

// cronJobListClient — a test client.Client: only the CronJob List is implemented, via a fake clientset
// (so the reactors injecting LIST errors keep working).
type cronJobListClient struct {
	clientset kubernetes.Interface
}

func (c cronJobListClient) List(ctx context.Context, list client.ObjectList, _ ...client.ListOption) error {
	cronJobs, ok := list.(*batchv1.CronJobList)
	if !ok {
		return errCronJobClientNotImplemented
	}

	listed, err := c.clientset.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{
		LabelSelector: kube.OwnerLabelSelector,
	})
	if err != nil {
		return err
	}

	cronJobs.Items = listed.Items

	return nil
}

func (c cronJobListClient) Get(context.Context, client.ObjectKey, client.Object, ...client.GetOption) error {
	return errCronJobClientNotImplemented
}

func (c cronJobListClient) Create(context.Context, client.Object, ...client.CreateOption) error {
	return errCronJobClientNotImplemented
}

func (c cronJobListClient) Delete(context.Context, client.Object, ...client.DeleteOption) error {
	return errCronJobClientNotImplemented
}

func (c cronJobListClient) Update(context.Context, client.Object, ...client.UpdateOption) error {
	return errCronJobClientNotImplemented
}

func (c cronJobListClient) Patch(context.Context, client.Object, client.Patch, ...client.PatchOption) error {
	return errCronJobClientNotImplemented
}

func (c cronJobListClient) DeleteAllOf(context.Context, client.Object, ...client.DeleteAllOfOption) error {
	return errCronJobClientNotImplemented
}

func (c cronJobListClient) Status() client.StatusWriter {
	return nil
}

func (c cronJobListClient) SubResource(string) client.SubResourceClient {
	return nil
}

func (c cronJobListClient) Apply(context.Context, runtime.ApplyConfiguration, ...client.ApplyOption) error {
	return errCronJobClientNotImplemented
}

func (c cronJobListClient) Scheme() *runtime.Scheme {
	return nil
}

func (c cronJobListClient) RESTMapper() meta.RESTMapper {
	return nil
}

func (c cronJobListClient) GroupVersionKindFor(runtime.Object) (schema.GroupVersionKind, error) {
	return schema.GroupVersionKind{}, errCronJobClientNotImplemented
}

func (c cronJobListClient) IsObjectNamespaced(runtime.Object) (bool, error) {
	return false, errCronJobClientNotImplemented
}
