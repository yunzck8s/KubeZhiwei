package main

import (
	"strings"
	"testing"
)

func TestValidateYAMLStream(t *testing.T) {
	t.Run("accepts valid StatefulSet with podAntiAffinity matchLabels", func(t *testing.T) {
		yamlDoc := `
# leading comment
---
apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: kubea-valkey
  namespace: default
spec:
  serviceName: kubea-valkey-headless
  selector:
    matchLabels:
      app.kubernetes.io/name: valkey
  template:
    metadata:
      labels:
        app.kubernetes.io/name: valkey
    spec:
      affinity:
        podAntiAffinity:
          preferredDuringSchedulingIgnoredDuringExecution:
            - weight: 100
              podAffinityTerm:
                topologyKey: kubernetes.io/hostname
                labelSelector:
                  matchLabels:
                    app.kubernetes.io/name: valkey
      containers:
        - name: valkey
          image: valkey/valkey:9.1.4-alpine
---
# trailing empty comment doc
`
		count, docs, err := validateYAMLStream(strings.NewReader(yamlDoc))
		if err != nil {
			t.Fatalf("expected valid StatefulSet to pass, got: %v", err)
		}
		if count != 1 || len(docs) != 1 {
			t.Fatalf("expected 1 parsed doc, got count=%d len=%d", count, len(docs))
		}
	})

	t.Run("rejects bd88f533 regression missing matchLabels under labelSelector", func(t *testing.T) {
		badYAML := `
apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: kubea-valkey
spec:
  serviceName: kubea-valkey-headless
  selector:
    matchLabels:
      app.kubernetes.io/name: valkey
  template:
    metadata:
      labels:
        app.kubernetes.io/name: valkey
    spec:
      affinity:
        podAntiAffinity:
          preferredDuringSchedulingIgnoredDuringExecution:
            - weight: 100
              podAffinityTerm:
                topologyKey: kubernetes.io/hostname
                labelSelector:
                  app.kubernetes.io/name: valkey
      containers:
        - name: valkey
          image: valkey/valkey:9.1.4-alpine
`
		_, _, err := validateYAMLStream(strings.NewReader(badYAML))
		if err == nil {
			t.Fatal("expected strict decoding error for missing matchLabels under labelSelector")
		}
		if !strings.Contains(err.Error(), "app.kubernetes.io/name") {
			t.Fatalf("expected error to mention unknown field app.kubernetes.io/name, got: %v", err)
		}
	})

	t.Run("rejects unknown field in Deployment and unrecognized GVK", func(t *testing.T) {
		unknownField := `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: kubea
spec:
  replicas: 1
  typoField: true
  selector:
    matchLabels:
      app: kubea
  template:
    metadata:
      labels:
        app: kubea
    spec:
      containers:
        - name: kubea
          image: kubea:latest
`
		if _, _, err := validateYAMLStream(strings.NewReader(unknownField)); err == nil {
			t.Fatal("expected error for unknown Deployment field typoField")
		}

		unknownGVK := `
apiVersion: custom.example.com/v1
kind: WeirdResource
metadata:
  name: test
`
		if _, _, err := validateYAMLStream(strings.NewReader(unknownGVK)); err == nil {
			t.Fatal("expected error for unrecognized GVK")
		}
	})

	t.Run("allows allowlisted monitoring PodMonitor CRD", func(t *testing.T) {
		podMonitor := `
apiVersion: monitoring.coreos.com/v1
kind: PodMonitor
metadata:
  name: kubea-monitor
spec:
  selector:
    matchLabels:
      app: kubea
`
		count, _, err := validateYAMLStream(strings.NewReader(podMonitor))
		if err != nil {
			t.Fatalf("expected allowlisted PodMonitor to pass, got: %v", err)
		}
		if count != 1 {
			t.Fatalf("expected count 1, got %d", count)
		}
	})
}
