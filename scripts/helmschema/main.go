package main

import (
	"bufio"
	"bytes"
	stdjson "encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"
	k8sjson "k8s.io/apimachinery/pkg/runtime/serializer/json"
	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/kubernetes/scheme"
	sigsyaml "sigs.k8s.io/yaml"
)

var allowlistedCRDs = map[schema.GroupVersionKind]struct{}{
	{Group: "monitoring.coreos.com", Version: "v1", Kind: "PodMonitor"}:             {},
	{Group: "operator.victoriametrics.com", Version: "v1beta1", Kind: "VMPodScrape"}: {},
	{Group: "operator.victoriametrics.com", Version: "v1beta1", Kind: "VMServiceScrape"}: {
	},
}

func validateYAMLStream(r io.Reader) (int, []map[string]any, error) {
	strictDec := k8sjson.NewSerializerWithOptions(
		k8sjson.DefaultMetaFactory,
		scheme.Scheme,
		scheme.Scheme,
		k8sjson.SerializerOptions{Yaml: true, Strict: true},
	)

	reader := k8syaml.NewYAMLReader(bufio.NewReader(r))
	docs := make([]map[string]any, 0)
	docIndex := 0

	for {
		rawDoc, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return len(docs), nil, fmt.Errorf("read YAML document #%d: %w", docIndex+1, err)
		}
		if len(bytes.TrimSpace(rawDoc)) == 0 {
			continue
		}

		var obj map[string]any
		if err := sigsyaml.Unmarshal(rawDoc, &obj); err != nil {
			return len(docs), nil, fmt.Errorf("parse YAML document #%d: %w", docIndex+1, err)
		}
		if len(obj) == 0 {
			continue
		}
		docIndex++

		apiVersion, _ := obj["apiVersion"].(string)
		kind, _ := obj["kind"].(string)
		meta, _ := obj["metadata"].(map[string]any)
		name, _ := meta["name"].(string)

		apiVersion = strings.TrimSpace(apiVersion)
		kind = strings.TrimSpace(kind)
		name = strings.TrimSpace(name)
		if apiVersion == "" || kind == "" || name == "" {
			return len(docs), nil, fmt.Errorf(
				"doc #%d missing required apiVersion/kind/metadata.name (apiVersion=%q kind=%q name=%q)",
				docIndex, apiVersion, kind, name,
			)
		}

		gv, err := schema.ParseGroupVersion(apiVersion)
		if err != nil {
			return len(docs), nil, fmt.Errorf("doc #%d (%s %s/%s) invalid apiVersion: %w", docIndex, apiVersion, kind, name, err)
		}
		gvk := gv.WithKind(kind)

		if scheme.Scheme.Recognizes(gvk) {
			if _, _, err := strictDec.Decode(rawDoc, &gvk, nil); err != nil {
				return len(docs), nil, fmt.Errorf("doc #%d (%s %s/%s) strict schema check failed: %w", docIndex, apiVersion, kind, name, err)
			}
		} else if _, ok := allowlistedCRDs[gvk]; !ok {
			return len(docs), nil, fmt.Errorf("doc #%d (%s %s/%s) unrecognized GroupVersionKind %s", docIndex, apiVersion, kind, name, gvk.String())
		}

		docs = append(docs, obj)
	}

	return len(docs), docs, nil
}

func main() {
	dumpJSON := flag.Bool("dump-json", false, "validate stdin YAML stream and print parsed JSON objects to stdout")
	flag.Parse()

	count, docs, err := validateYAMLStream(os.Stdin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[helmschema] FAILED: %v\n", err)
		os.Exit(1)
	}

	if *dumpJSON {
		enc := stdjson.NewEncoder(os.Stdout)
		if err := enc.Encode(docs); err != nil {
			fmt.Fprintf(os.Stderr, "[helmschema] JSON encode failed: %v\n", err)
			os.Exit(1)
		}
		return
	}

	fmt.Printf("[helmschema] PASSED (%d Kubernetes resources strictly decoded)\n", count)
}
