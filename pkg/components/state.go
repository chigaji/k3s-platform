package components

import (
	"context"
	"encoding/json"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const installStatusName = "platform-cli-install-status"

type ConfigMapStatusStore struct {
	client    kubernetes.Interface
	namespace string
}

func NewConfigMapStatusStore(client kubernetes.Interface, namespace string) (*ConfigMapStatusStore, error) {
	if client == nil || namespace == "" {
		return nil, fmt.Errorf("status store requires a Kubernetes client and namespace")
	}
	return &ConfigMapStatusStore{client: client, namespace: namespace}, nil
}

func (s *ConfigMapStatusStore) Save(ctx context.Context, clusterUID string, state ComponentReport) error {
	encoded, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("encode install status: %w", err)
	}
	configMaps := s.client.CoreV1().ConfigMaps(s.namespace)
	for attempts := 0; attempts < 4; attempts++ {
		current, err := configMaps.Get(ctx, installStatusName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			_, err = configMaps.Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: installStatusName,
				Labels: map[string]string{"app.kubernetes.io/managed-by": "platform-cli", "platform.chigaji.dev/type": "install-status"}},
				Data: map[string]string{"clusterUID": clusterUID, string(state.Name) + ".json": string(encoded)}}, metav1.CreateOptions{})
			if err == nil {
				return nil
			}
		} else if err == nil {
			if current.Data == nil {
				current.Data = map[string]string{}
			}
			if current.Data["clusterUID"] != "" && current.Data["clusterUID"] != clusterUID {
				return fmt.Errorf("install status belongs to a different Kubernetes cluster")
			}
			current.Data["clusterUID"] = clusterUID
			current.Data[string(state.Name)+".json"] = string(encoded)
			_, err = configMaps.Update(ctx, current, metav1.UpdateOptions{})
			if err == nil {
				return nil
			}
		}
		if !apierrors.IsConflict(err) && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("persist install status: %w", err)
		}
	}
	return fmt.Errorf("persist install status: too many concurrent updates")
}
