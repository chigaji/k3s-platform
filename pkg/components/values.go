package components

import (
	"fmt"
	"os"
	"strings"

	embedded "github.com/chigaji/platform-cli/configs/values"
	"helm.sh/helm/v3/pkg/strvals"
	"sigs.k8s.io/yaml"
)

var allowedSetSegments = map[string]bool{
	"replicaCount": true, "replicas": true, "resources": true, "requests": true,
	"limits": true, "cpu": true, "memory": true, "persistence": true,
	"storageClass": true, "size": true, "enabled": true, "expose": true,
	"type": true, "ingress": true, "hosts": true, "externalURL": true,
	"domain": true, "service": true, "annotations": true,
	"controller": true, "server": true, "repoServer": true, "applicationSet": true,
	"webhook": true, "certController": true, "global": true, "logging": true,
}

func buildValues(dist Distribution, sources []ValuesSource, set map[string]string) (map[string]any, error) {
	raw, err := embedded.Files.ReadFile(dist.ValuesFile)
	if err != nil {
		return nil, fmt.Errorf("load embedded values for %s: %w", dist.Name, err)
	}
	values := map[string]any{}
	if err := yaml.Unmarshal(raw, &values); err != nil {
		return nil, fmt.Errorf("decode embedded values for %s: %w", dist.Name, err)
	}
	for _, source := range sources {
		if source.Name != "" && source.Name != string(dist.Name) {
			continue
		}
		layer := source.Values
		if source.Path != "" {
			raw, err := os.ReadFile(source.Path)
			if err != nil {
				return nil, fmt.Errorf("read values file %q: %w", source.Path, err)
			}
			layer = map[string]any{}
			if err := yaml.Unmarshal(raw, &layer); err != nil {
				return nil, fmt.Errorf("decode values file %q: %w", source.Path, err)
			}
		}
		mergeValues(values, layer)
	}
	for key, value := range set {
		prefix := string(dist.Name) + "."
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		key = strings.TrimPrefix(key, prefix)
		if err := validateSetKey(key); err != nil {
			return nil, err
		}
		if err := strvals.ParseIntoString(key+"="+value, values); err != nil {
			return nil, fmt.Errorf("parse --set %s: %w", key, err)
		}
	}
	if err := rejectSecretValues(values, nil); err != nil {
		return nil, err
	}
	return values, nil
}

func rejectSecretValues(value any, path []string) error {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			current := append(append([]string(nil), path...), key)
			if text, ok := child.(string); ok && text != "" && sensitiveValueKey(key) {
				return fmt.Errorf("values key %s contains secret material; reference a pre-created Kubernetes Secret instead", strings.Join(current, "."))
			}
			if err := rejectSecretValues(child, current); err != nil {
				return err
			}
		}
	case []any:
		for _, child := range typed {
			if err := rejectSecretValues(child, path); err != nil {
				return err
			}
		}
	}
	return nil
}

func sensitiveValueKey(key string) bool {
	lower := strings.ToLower(key)
	if strings.Contains(lower, "existingsecret") || strings.HasSuffix(lower, "secretname") ||
		strings.HasSuffix(lower, "secretkey") || strings.HasSuffix(lower, "passwordkey") || lower == "imagepullsecrets" {
		return false
	}
	return strings.Contains(lower, "password") || strings.Contains(lower, "token") || lower == "secret" || strings.Contains(lower, "privatekey")
}

func mergeValues(dst, src map[string]any) {
	for key, value := range src {
		if child, ok := value.(map[string]any); ok {
			current, _ := dst[key].(map[string]any)
			if current == nil {
				current = map[string]any{}
				dst[key] = current
			}
			mergeValues(current, child)
			continue
		}
		dst[key] = value
	}
}

func validateSetKey(key string) error {
	for _, segment := range strings.Split(key, ".") {
		if !allowedSetSegments[segment] {
			return fmt.Errorf("--set key %q is not in the non-sensitive override allow-list; use a reviewed values file", key)
		}
	}
	return nil
}
