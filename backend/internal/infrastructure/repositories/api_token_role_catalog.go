package repositories

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	apitoken "github.com/takutakahashi/agentapi-proxy/internal/usecases/api_token"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const roleCatalogKey = "agentapi-api-token-roles"
const roleCatalogDataKey = "roles.json"

type APITokenRoleCatalogRepository struct {
	store     kvstore.Store
	namespace string
}

func NewAPITokenRoleCatalogRepository(store kvstore.Store, namespace string) *APITokenRoleCatalogRepository {
	return &APITokenRoleCatalogRepository{store: store, namespace: namespace}
}

func (r *APITokenRoleCatalogRepository) Load(ctx context.Context) (apitoken.RoleCatalogDocument, error) {
	record, err := r.store.Get(ctx, kvstore.KindConfigMap, r.namespace, roleCatalogKey)
	if errors.Is(err, kvstore.ErrNotFound) || apierrors.IsNotFound(err) {
		return apitoken.RoleCatalogDocument{Revision: "0", Roles: []apitoken.CustomRole{}}, nil
	}
	if err != nil {
		return apitoken.RoleCatalogDocument{}, err
	}
	var object corev1.ConfigMap
	if err := json.Unmarshal(record.Value, &object); err != nil {
		return apitoken.RoleCatalogDocument{}, err
	}
	doc := apitoken.RoleCatalogDocument{Revision: strconv.FormatInt(record.Version, 10)}
	err = json.Unmarshal([]byte(object.Data[roleCatalogDataKey]), &doc.Roles)
	if err == nil && doc.Roles == nil {
		err = errors.New("missing role catalog")
	}
	return doc, err
}

func (r *APITokenRoleCatalogRepository) Save(ctx context.Context, doc apitoken.RoleCatalogDocument) (apitoken.RoleCatalogDocument, error) {
	version, err := strconv.ParseInt(doc.Revision, 10, 64)
	if err != nil || version < 0 || strconv.FormatInt(version, 10) != doc.Revision {
		return apitoken.RoleCatalogDocument{}, apitoken.ErrInvalidRoleCatalog
	}
	roles, err := json.Marshal(doc.Roles)
	if err != nil {
		return apitoken.RoleCatalogDocument{}, err
	}
	if len(roles) > apitoken.MaxRoleCatalogBytes {
		return apitoken.RoleCatalogDocument{}, apitoken.ErrInvalidRoleCatalog
	}
	labels := map[string]string{"agentapi.proxy/type": "api-token-role-catalog"}
	object := corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: roleCatalogKey, Namespace: r.namespace, Labels: labels},
		Data:       map[string]string{roleCatalogDataKey: string(roles)},
	}
	value, err := json.Marshal(object)
	if err != nil {
		return apitoken.RoleCatalogDocument{}, err
	}
	record := kvstore.Record{Kind: kvstore.KindConfigMap, Namespace: r.namespace, Key: roleCatalogKey, Value: value, Labels: labels, Version: version}
	if version == 0 {
		record, err = r.store.Create(ctx, record)
	} else {
		record, err = r.store.Update(ctx, record)
	}
	if errors.Is(err, kvstore.ErrConflict) || errors.Is(err, kvstore.ErrNotFound) ||
		apierrors.IsAlreadyExists(err) || apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
		return apitoken.RoleCatalogDocument{}, apitoken.ErrRoleCatalogConflict
	}
	if err != nil {
		return apitoken.RoleCatalogDocument{}, err
	}
	doc.Revision = strconv.FormatInt(record.Version, 10)
	return doc, nil
}
