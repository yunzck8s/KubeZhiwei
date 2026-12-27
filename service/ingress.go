package service

import (
	"github.com/yunzck8s/KubeZhiwei/config"
	"context"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

func HasIngressResource(clientset *kubernetes.Clientset) (bool, error) {
	ingresses, err := clientset.NetworkingV1().Ingresses(config.AppNamespace()).List(context.TODO(), metav1.ListOptions{})
	if err != nil {
		return false, err
	}
	if len(ingresses.Items) > 0 {
		return true, nil
	}
	return false, nil
}
