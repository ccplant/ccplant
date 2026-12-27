package kvstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	jsonpatch "github.com/evanphx/json-patch/v5"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	applycore "k8s.io/client-go/applyconfigurations/core/v1"
	"k8s.io/client-go/kubernetes"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
)

var secretResource = schema.GroupResource{Resource: "secrets"}
var configMapResource = schema.GroupResource{Resource: "configmaps"}

// KubernetesAdapter routes Secret and ConfigMap KV operations through Store.
type KubernetesAdapter struct {
	nativeSecrets bool
	kubernetes.Interface
	store Store
}

func NewKubernetesAdapter(base kubernetes.Interface, store Store) kubernetes.Interface {
	return &KubernetesAdapter{Interface: base, store: store}
}

// ApplicationPersistence also protects native Kubernetes ConfigMaps when
// no SQL adapter is configured. Native Secrets retain their watch semantics.
func ApplicationPersistence(base kubernetes.Interface, store Store) kubernetes.Interface {
	if store != nil {
		return NewKubernetesAdapter(base, store)
	}
	return &KubernetesAdapter{Interface: base, store: ForApplication(NewKubernetesStore(base)), nativeSecrets: true}
}

func (c *KubernetesAdapter) CoreV1() typedcorev1.CoreV1Interface {
	return &coreAdapter{nativeSecrets: c.nativeSecrets, CoreV1Interface: c.Interface.CoreV1(), store: c.store}
}

type coreAdapter struct {
	nativeSecrets bool
	typedcorev1.CoreV1Interface
	store Store
}

func (c *coreAdapter) Secrets(namespace string) typedcorev1.SecretInterface {
	if c.nativeSecrets {
		return c.CoreV1Interface.Secrets(namespace)
	}
	return &secretAdapter{SecretInterface: c.CoreV1Interface.Secrets(namespace), store: c.store, namespace: namespace}
}

func (c *coreAdapter) ConfigMaps(namespace string) typedcorev1.ConfigMapInterface {
	return &configMapAdapter{store: c.store, namespace: namespace}
}

type secretAdapter struct {
	typedcorev1.SecretInterface
	store     Store
	namespace string
}

func (a *secretAdapter) Create(ctx context.Context, object *corev1.Secret, opts metav1.CreateOptions) (*corev1.Secret, error) {
	object = materializeSecretStringData(object)
	value, err := json.Marshal(object)
	if err != nil {
		return nil, err
	}
	record, err := a.store.Create(ctx, Record{Kind: KindSecret, Namespace: a.namespace, Key: object.Name, Labels: object.Labels, Value: value})
	if err != nil {
		return nil, createStorageError(secretResource, object.Name, err)
	}
	result := object.DeepCopy()
	result.Namespace = a.namespace
	result.ResourceVersion = strconv.FormatInt(record.Version, 10)
	return result, nil
}

func (a *secretAdapter) Update(ctx context.Context, object *corev1.Secret, opts metav1.UpdateOptions) (*corev1.Secret, error) {
	object = materializeSecretStringData(object)
	version, _ := strconv.ParseInt(object.ResourceVersion, 10, 64)
	value, err := json.Marshal(object)
	if err != nil {
		return nil, err
	}
	record, err := a.store.Update(ctx, Record{Kind: KindSecret, Namespace: a.namespace, Key: object.Name, Labels: object.Labels, Value: value, Version: version})
	if err != nil {
		return nil, storageError(secretResource, object.Name, err)
	}
	result := object.DeepCopy()
	result.ResourceVersion = strconv.FormatInt(record.Version, 10)
	return result, nil
}

func (a *secretAdapter) Get(ctx context.Context, name string, opts metav1.GetOptions) (*corev1.Secret, error) {
	record, err := a.store.Get(ctx, KindSecret, a.namespace, name)
	if err != nil {
		return nil, storageError(secretResource, name, err)
	}
	var object corev1.Secret
	if err := json.Unmarshal(record.Value, &object); err != nil {
		return nil, err
	}
	object = *materializeSecretStringData(&object)
	object.Namespace = a.namespace
	object.ResourceVersion = strconv.FormatInt(record.Version, 10)
	return &object, nil
}

func (a *secretAdapter) Delete(ctx context.Context, name string, opts metav1.DeleteOptions) error {
	record, err := a.store.Get(ctx, KindSecret, a.namespace, name)
	if err == nil {
		if preconditions := opts.Preconditions; preconditions != nil && preconditions.ResourceVersion != nil &&
			*preconditions.ResourceVersion != strconv.FormatInt(record.Version, 10) {
			return storageError(secretResource, name, ErrConflict)
		}
		err = a.store.Delete(ctx, KindSecret, a.namespace, name, record.Version)
	}
	if err != nil {
		return storageError(secretResource, name, err)
	}
	return nil
}

func (a *secretAdapter) List(ctx context.Context, opts metav1.ListOptions) (*corev1.SecretList, error) {
	records, err := a.store.List(ctx, Query{Kind: KindSecret, Namespace: a.namespace, LabelSelector: opts.LabelSelector})
	if err != nil {
		return nil, err
	}
	selector, err := labels.Parse(opts.LabelSelector)
	if err != nil {
		return nil, apierrors.NewBadRequest(err.Error())
	}
	result := &corev1.SecretList{}
	for _, record := range records {
		var object corev1.Secret
		if err := json.Unmarshal(record.Value, &object); err != nil {
			return nil, err
		}
		object = *materializeSecretStringData(&object)
		object.ResourceVersion = strconv.FormatInt(record.Version, 10)
		if selector.Matches(labels.Set(object.Labels)) {
			result.Items = append(result.Items, object)
		}
	}
	return result, nil
}

// The Kubernetes apiserver converts write-only stringData into Data before a
// Secret is persisted. The KV adapter must provide the same contract, both for
// new writes and for records written by older adapter versions.
func materializeSecretStringData(object *corev1.Secret) *corev1.Secret {
	if object == nil || len(object.StringData) == 0 {
		return object
	}
	copy := object.DeepCopy()
	if copy.Data == nil {
		copy.Data = make(map[string][]byte, len(copy.StringData))
	}
	for key, value := range copy.StringData {
		copy.Data[key] = []byte(value)
	}
	copy.StringData = nil
	return copy
}

type configMapAdapter struct {
	store     Store
	namespace string
}

func (a *configMapAdapter) Create(ctx context.Context, object *corev1.ConfigMap, opts metav1.CreateOptions) (*corev1.ConfigMap, error) {
	value, err := json.Marshal(object)
	if err != nil {
		return nil, err
	}
	record, err := a.store.Create(ctx, Record{Kind: KindConfigMap, Namespace: a.namespace, Key: object.Name, Labels: object.Labels, Value: value})
	if err != nil {
		return nil, createStorageError(configMapResource, object.Name, err)
	}
	result := object.DeepCopy()
	result.Namespace = a.namespace
	result.ResourceVersion = strconv.FormatInt(record.Version, 10)
	return result, nil
}

func (a *configMapAdapter) Update(ctx context.Context, object *corev1.ConfigMap, opts metav1.UpdateOptions) (*corev1.ConfigMap, error) {
	version, _ := strconv.ParseInt(object.ResourceVersion, 10, 64)
	value, err := json.Marshal(object)
	if err != nil {
		return nil, err
	}
	record, err := a.store.Update(ctx, Record{Kind: KindConfigMap, Namespace: a.namespace, Key: object.Name, Labels: object.Labels, Value: value, Version: version})
	if err != nil {
		return nil, storageError(configMapResource, object.Name, err)
	}
	result := object.DeepCopy()
	result.ResourceVersion = strconv.FormatInt(record.Version, 10)
	return result, nil
}

func (a *configMapAdapter) Patch(ctx context.Context, name string, patchType types.PatchType, data []byte, opts metav1.PatchOptions, subresources ...string) (*corev1.ConfigMap, error) {
	if len(subresources) > 0 {
		return nil, apierrors.NewBadRequest("ConfigMap subresource patches are not supported")
	}
	if patchType != types.MergePatchType {
		return nil, apierrors.NewBadRequest(fmt.Sprintf("unsupported ConfigMap patch type %q", patchType))
	}

	// Store.Update provides optimistic concurrency through Record.Version.
	// Retry conflicts so independent merge patches retain Kubernetes' atomic
	// patch behavior instead of losing one of the updates.
	const maxRetries = 3
	for attempt := 0; attempt < maxRetries; attempt++ {
		record, err := a.store.Get(ctx, KindConfigMap, a.namespace, name)
		if err != nil {
			return nil, storageError(configMapResource, name, err)
		}
		merged, err := jsonpatch.MergePatch(record.Value, data)
		if err != nil {
			return nil, apierrors.NewBadRequest(err.Error())
		}

		var object corev1.ConfigMap
		if err := json.Unmarshal(merged, &object); err != nil {
			return nil, apierrors.NewBadRequest(err.Error())
		}
		if object.Name != "" && object.Name != name {
			return nil, apierrors.NewBadRequest("metadata.name cannot be changed by a patch")
		}
		object.Name = name
		object.Namespace = a.namespace

		value, err := json.Marshal(&object)
		if err != nil {
			return nil, err
		}
		updated, err := a.store.Update(ctx, Record{
			Kind:      KindConfigMap,
			Namespace: a.namespace,
			Key:       name,
			Labels:    object.Labels,
			Value:     value,
			Version:   record.Version,
		})
		if err == nil {
			object.ResourceVersion = strconv.FormatInt(updated.Version, 10)
			return &object, nil
		}
		if !errors.Is(err, ErrConflict) {
			return nil, storageError(configMapResource, name, err)
		}
	}

	return nil, apierrors.NewConflict(configMapResource, name, ErrConflict)
}

func (a *configMapAdapter) Get(ctx context.Context, name string, opts metav1.GetOptions) (*corev1.ConfigMap, error) {
	record, err := a.store.Get(ctx, KindConfigMap, a.namespace, name)
	if err != nil {
		return nil, storageError(configMapResource, name, err)
	}
	var object corev1.ConfigMap
	if err := json.Unmarshal(record.Value, &object); err != nil {
		return nil, err
	}
	object.Namespace = a.namespace
	object.ResourceVersion = strconv.FormatInt(record.Version, 10)
	return &object, nil
}

func (a *configMapAdapter) Delete(ctx context.Context, name string, opts metav1.DeleteOptions) error {
	record, err := a.store.Get(ctx, KindConfigMap, a.namespace, name)
	if err == nil && opts.Preconditions != nil {
		if version := opts.Preconditions.ResourceVersion; version != nil && *version != strconv.FormatInt(record.Version, 10) {
			err = ErrConflict
		}
		if uid := opts.Preconditions.UID; err == nil && uid != nil {
			var object corev1.ConfigMap
			if err = json.Unmarshal(record.Value, &object); err == nil && object.UID != *uid {
				err = ErrConflict
			}
		}
	}
	if err == nil {
		err = a.store.Delete(ctx, KindConfigMap, a.namespace, name, record.Version)
	}
	if err != nil {
		return storageError(configMapResource, name, err)
	}
	return nil
}

func (a *configMapAdapter) List(ctx context.Context, opts metav1.ListOptions) (*corev1.ConfigMapList, error) {
	records, err := a.store.List(ctx, Query{Kind: KindConfigMap, Namespace: a.namespace, LabelSelector: opts.LabelSelector})
	if err != nil {
		return nil, err
	}
	selector, err := labels.Parse(opts.LabelSelector)
	if err != nil {
		return nil, apierrors.NewBadRequest(err.Error())
	}
	result := &corev1.ConfigMapList{}
	for _, record := range records {
		var object corev1.ConfigMap
		if err := json.Unmarshal(record.Value, &object); err != nil {
			return nil, err
		}
		object.ResourceVersion = strconv.FormatInt(record.Version, 10)
		if selector.Matches(labels.Set(object.Labels)) {
			result.Items = append(result.Items, object)
		}
	}
	return result, nil
}

func storageError(resource schema.GroupResource, name string, err error) error {
	switch {
	case errors.Is(err, ErrNotFound):
		return apierrors.NewNotFound(resource, name)
	case errors.Is(err, ErrConflict):
		return apierrors.NewConflict(resource, name, err)
	default:
		return err
	}
}

func createStorageError(resource schema.GroupResource, name string, err error) error {
	if errors.Is(err, ErrConflict) {
		return apierrors.NewAlreadyExists(resource, name)
	}
	return storageError(resource, name, err)
}

// Never fall through to an unguarded native client for bulk operations or
// server-side apply. These operations are not part of the application KV API.
func (*configMapAdapter) Watch(context.Context, metav1.ListOptions) (watch.Interface, error) {
	return nil, ErrAccessDenied
}
func (*configMapAdapter) Apply(context.Context, *applycore.ConfigMapApplyConfiguration, metav1.ApplyOptions) (*corev1.ConfigMap, error) {
	return nil, ErrAccessDenied
}
func (*configMapAdapter) DeleteCollection(context.Context, metav1.DeleteOptions, metav1.ListOptions) error {
	return ErrAccessDenied
}
