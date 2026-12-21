package httpapi

import (
	"context"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
)

func loadOpenAPI(t *testing.T) *openapi3.T {
	t.Helper()
	loader := openapi3.NewLoader()
	loader.IsExternalRefsAllowed = true
	doc, err := loader.LoadFromFile("../../docs/openapi.yaml")
	if err != nil {
		t.Fatalf("load openapi.yaml: %v", err)
	}
	if err := doc.Validate(context.Background()); err != nil {
		t.Fatalf("validate openapi.yaml: %v", err)
	}
	return doc
}

func TestOpenAPIDocumentsAPITokenScheme(t *testing.T) {
	doc := loadOpenAPI(t)

	scheme, ok := doc.Components.SecuritySchemes["apiToken"]
	if !ok || scheme.Value == nil {
		t.Fatal("OpenAPI is missing the apiToken security scheme")
	}
	if scheme.Value.Type != "http" || scheme.Value.Scheme != "bearer" {
		t.Fatalf("apiToken scheme = %+v, want http bearer", scheme.Value)
	}

	item := doc.Paths.Find("/v1/short-links")
	if item == nil || item.Post == nil {
		t.Fatal("OpenAPI is missing POST /v1/short-links")
	}
	if item.Post.Security == nil {
		t.Fatal("POST /v1/short-links has no security requirements")
	}
	for _, requirement := range *item.Post.Security {
		if _, ok := requirement["apiToken"]; ok {
			return
		}
	}
	t.Fatal("POST /v1/short-links does not advertise the apiToken scheme")
}

func TestOpenAPICoversEveryRoute(t *testing.T) {
	doc := loadOpenAPI(t)

	routes := make(map[string]bool)
	for _, rt := range newServer(Deps{}).routeInventory() {
		routes[strings.ToUpper(rt.Method)+" "+rt.Pattern] = true

		item := doc.Paths.Find(rt.Pattern)
		if item == nil {
			t.Errorf("OpenAPI is missing path %s", rt.Pattern)
			continue
		}
		if item.GetOperation(rt.Method) == nil {
			t.Errorf("OpenAPI is missing %s %s", rt.Method, rt.Pattern)
		}
	}

	for path, item := range doc.Paths.Map() {
		for method := range item.Operations() {
			key := strings.ToUpper(method) + " " + path
			if !routes[key] {
				t.Errorf("OpenAPI documents %s but the server does not register it", key)
			}
		}
	}
}
