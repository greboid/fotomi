package api

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// openAPISpec covers only the schema features used by the Immich spec.
type openAPISpec struct {
	Paths      map[string]map[string]openAPIOperation `json:"paths"`
	Components struct {
		Schemas map[string]*openAPISchema `json:"schemas"`
	} `json:"components"`
}

type openAPIOperation struct {
	Responses map[string]struct {
		Content map[string]struct {
			Schema *openAPISchema `json:"schema"`
		} `json:"content"`
	} `json:"responses"`
}

type openAPISchema struct {
	Ref        string                    `json:"$ref"`
	Type       string                    `json:"type"`
	Format     string                    `json:"format"`
	Nullable   bool                      `json:"nullable"`
	Required   []string                  `json:"required"`
	Properties map[string]*openAPISchema `json:"properties"`
	Items      *openAPISchema            `json:"items"`
	Enum       []any                     `json:"enum"`
	AllOf      []*openAPISchema          `json:"allOf"`
	AnyOf      []*openAPISchema          `json:"anyOf"`
	OneOf      []*openAPISchema          `json:"oneOf"`
	Pattern    string                    `json:"pattern"`
	Minimum    *float64                  `json:"minimum"`
	Maximum    *float64                  `json:"maximum"`
}

// loadImmichSpec skips the test if FOTOMI_IMMICH_SPEC is unset.
func loadImmichSpec(t *testing.T) *openAPISpec {
	t.Helper()
	path := os.Getenv("FOTOMI_IMMICH_SPEC")
	if path == "" {
		t.Skip("FOTOMI_IMMICH_SPEC not set; see docs/dev.md")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var spec openAPISpec
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	return &spec
}

func (s *openAPISpec) resolve(schema *openAPISchema) *openAPISchema {
	for schema != nil && schema.Ref != "" {
		schema = s.Components.Schemas[strings.TrimPrefix(schema.Ref, "#/components/schemas/")]
	}
	return schema
}

func (s *openAPISpec) responseSchema(t *testing.T, method, path string, status int) *openAPISchema {
	t.Helper()
	op, ok := s.Paths[path][strings.ToLower(method)]
	if !ok {
		t.Errorf("%s %s is not in the Immich spec", method, path)
		return nil
	}
	res, ok := op.Responses[fmt.Sprint(status)]
	if !ok {
		t.Errorf("%s %s: status %d is not a documented response", method, path, status)
		return nil
	}
	if c, ok := res.Content["application/json"]; ok {
		return c.Schema
	}
	return nil
}

var patternCache = map[string]*regexp.Regexp{}

func (s *openAPISpec) validate(schema *openAPISchema, value any, at string) []string {
	schema = s.resolve(schema)
	if schema == nil {
		return nil
	}
	if value == nil {
		if schema.Nullable {
			return nil
		}
		// Nullability may be declared on a wrapping allOf.
		if len(schema.AllOf) == 1 && s.resolve(schema.AllOf[0]).Nullable {
			return nil
		}
		return []string{at + ": null is not allowed"}
	}
	if len(schema.AllOf) > 0 {
		var errs []string
		for _, sub := range schema.AllOf {
			errs = append(errs, s.validate(sub, value, at)...)
		}
		return errs
	}
	if alts := append(slices.Clone(schema.AnyOf), schema.OneOf...); len(alts) > 0 {
		for _, sub := range alts {
			if len(s.validate(sub, value, at)) == 0 {
				return nil
			}
		}
		return []string{fmt.Sprintf("%s: %v matches none of the alternatives", at, value)}
	}
	if len(schema.Enum) > 0 && !slices.Contains(schema.Enum, value) {
		return []string{fmt.Sprintf("%s: %v is not one of %v", at, value, schema.Enum)}
	}

	switch schema.Type {
	case "object", "":
		obj, ok := value.(map[string]any)
		if !ok {
			if schema.Type == "" {
				return nil
			}
			return []string{fmt.Sprintf("%s: expected object, got %T", at, value)}
		}
		var errs []string
		for _, req := range schema.Required {
			if _, ok := obj[req]; !ok {
				errs = append(errs, at+"."+req+": required property missing")
			}
		}
		for name, v := range obj {
			if prop, ok := schema.Properties[name]; ok {
				errs = append(errs, s.validate(prop, v, at+"."+name)...)
			}
		}
		return errs
	case "array":
		arr, ok := value.([]any)
		if !ok {
			return []string{fmt.Sprintf("%s: expected array, got %T", at, value)}
		}
		var errs []string
		for i, v := range arr {
			errs = append(errs, s.validate(schema.Items, v, fmt.Sprintf("%s[%d]", at, i))...)
		}
		return errs
	case "string":
		str, ok := value.(string)
		if !ok {
			return []string{fmt.Sprintf("%s: expected string, got %T", at, value)}
		}
		if schema.Format == "date-time" {
			if _, err := time.Parse(time.RFC3339Nano, str); err != nil {
				return []string{fmt.Sprintf("%s: %q is not a date-time", at, str)}
			}
		}
		if schema.Pattern != "" {
			re, ok := patternCache[schema.Pattern]
			if !ok {
				re, _ = regexp.Compile(schema.Pattern)
				patternCache[schema.Pattern] = re
			}
			if re != nil && !re.MatchString(str) {
				return []string{fmt.Sprintf("%s: %q does not match %s", at, str, schema.Pattern)}
			}
		}
	case "integer", "number":
		n, ok := value.(float64)
		if !ok {
			return []string{fmt.Sprintf("%s: expected %s, got %T", at, schema.Type, value)}
		}
		if schema.Type == "integer" && n != float64(int64(n)) {
			return []string{fmt.Sprintf("%s: %v is not an integer", at, n)}
		}
		if (schema.Minimum != nil && n < *schema.Minimum) || (schema.Maximum != nil && n > *schema.Maximum) {
			return []string{fmt.Sprintf("%s: %v is out of range", at, n)}
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return []string{fmt.Sprintf("%s: expected boolean, got %T", at, value)}
		}
	}
	return nil
}
