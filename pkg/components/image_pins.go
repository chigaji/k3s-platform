package components

import (
	"bytes"
	"fmt"
	"io"
	"strings"

	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
)

type digestPostRenderer struct{ pins map[string]string }

func (r digestPostRenderer) Run(rendered *bytes.Buffer) (*bytes.Buffer, error) {
	decoder := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(rendered.Bytes()), 4096)
	output := new(bytes.Buffer)
	for {
		var object map[string]any
		if err := decoder.Decode(&object); err == io.EOF {
			break
		} else if err != nil {
			return nil, fmt.Errorf("decode Helm output for image pinning: %w", err)
		}
		if len(object) == 0 {
			continue
		}
		if err := rewriteImageFields(object, r.pins); err != nil {
			return nil, err
		}
		encoded, err := yaml.Marshal(object)
		if err != nil {
			return nil, fmt.Errorf("encode image-pinned Helm output: %w", err)
		}
		_, _ = output.WriteString("---\n")
		_, _ = output.Write(encoded)
	}
	return output, nil
}

func rewriteImageFields(value any, pins map[string]string) error {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			if key == "image" {
				if reference, ok := child.(string); ok && reference != "" {
					pinned, err := pinImageReference(reference, pins)
					if err != nil {
						return err
					}
					typed[key] = pinned
					continue
				}
			}
			if err := rewriteImageFields(child, pins); err != nil {
				return err
			}
		}
	case []any:
		for _, child := range typed {
			if err := rewriteImageFields(child, pins); err != nil {
				return err
			}
		}
	}
	return nil
}

func pinImageReference(reference string, pins map[string]string) (string, error) {
	if at := strings.LastIndex(reference, "@sha256:"); at >= 0 {
		digest := reference[at+len("@sha256:"):]
		if len(digest) != 64 {
			return "", fmt.Errorf("invalid image digest in rendered workload")
		}
		if len(pins) == 0 || containsDigest(pins, digest) {
			return reference, nil
		}
		return "", fmt.Errorf("rendered workload contains an unapproved image digest")
	}
	digest, ok := pins[reference]
	if !ok {
		name := reference[strings.LastIndex(reference, "/")+1:]
		for expected, candidate := range pins {
			if expected[strings.LastIndex(expected, "/")+1:] == name {
				if ok {
					return "", fmt.Errorf("rendered workload image mapping is ambiguous")
				}
				digest, ok = candidate, true
			}
		}
	}
	if !ok {
		return "", fmt.Errorf("rendered workload contains unpinned image %q", reference)
	}
	lastSlash, lastColon := strings.LastIndex(reference, "/"), strings.LastIndex(reference, ":")
	if lastColon <= lastSlash {
		return "", fmt.Errorf("rendered workload image %q has no immutable source tag", reference)
	}
	return reference[:lastColon] + "@sha256:" + digest, nil
}

func containsDigest(pins map[string]string, digest string) bool {
	for _, expected := range pins {
		if expected == digest {
			return true
		}
	}
	return false
}
