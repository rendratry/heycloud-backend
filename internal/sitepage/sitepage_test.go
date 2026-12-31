package sitepage

import (
	"os"
	"strings"
	"testing"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

func TestBuiltinTemplates(t *testing.T) {
	list, err := Builtin()
	if err != nil || len(list) != 3 {
		t.Fatalf("%d templates, %v", len(list), err)
	}
	for i, tpl := range list {
		page, err := Preview(tpl)
		if err != nil || strings.Contains(page, "ZgotmplZ") || strings.Contains(page, "<no value>") {
			t.Fatalf("%s: %v", tpl.Name, err)
		}
		// PREVIEW_DIR=/tmp/x go test ./internal/sitepage writes the pages out.
		if dir := os.Getenv("PREVIEW_DIR"); dir != "" {
			empty, _ := Render(tpl, "Toko Baru", "628123456789", nil)
			for name, html := range map[string]string{"full": page, "empty": empty} {
				if err := os.WriteFile(dir+"/"+string(rune('1'+i))+"-"+name+".html", []byte(html), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

func TestRenderEscapesClientContent(t *testing.T) {
	tpl := domain.SiteTemplate{
		HTML:   `<p>{{.site_name}}</p>{{range .items}}<a href="{{.link}}">{{.name}}</a><a href="https://wa.me/1?text={{.name}}">x</a>{{end}}`,
		Fields: domain.TemplateFields{{Key: "items", Type: "list", Columns: []domain.TemplateField{{Key: "name", Type: "text"}, {Key: "link", Type: "url"}}}},
	}
	page, err := Render(tpl, "<script>alert(1)</script>", "", domain.Content{"items": []any{map[string]any{"name": "Batik & <b>", "link": "javascript:alert(1)"}}})
	if err != nil || strings.Contains(page, "<script>") || strings.Contains(page, "<b>") || strings.Contains(page, "javascript:") || !strings.Contains(page, "Batik%20%26%20") {
		t.Fatalf("%v\n%s", err, page)
	}
}

func TestClean(t *testing.T) {
	fields := domain.TemplateFields{{Key: "title", Type: "text"}, {Key: "link", Type: "url"},
		{Key: "rows", Type: "list", Columns: []domain.TemplateField{{Key: "name", Type: "text"}}}}
	got, err := Clean(fields, domain.Content{"title": " Halo ", "unknown": "x", "rows": []any{map[string]any{"name": " "}, map[string]any{"name": "a"}}})
	if err != nil || got["title"] != "Halo" || got["link"] != "" || len(got["rows"].([]any)) != 1 || len(got) != 3 {
		t.Fatalf("%v %v", got, err)
	}
	for _, bad := range []domain.Content{
		{"title": 5}, {"title": strings.Repeat("a", 201)}, {"link": "http://a.id"}, {"link": "javascript:alert(1)"}, {"rows": "x"}, {"rows": []any{"x"}},
		{"rows": make([]any, 101)}, {"rows": []any{map[string]any{"name": []any{}}}},
	} {
		if _, err := Clean(fields, bad); err == nil {
			t.Errorf("%v must be refused", bad)
		}
	}
}

func TestValidate(t *testing.T) {
	text := domain.TemplateField{Key: "title", Type: "text"}
	for name, tpl := range map[string]domain.SiteTemplate{
		"syntax":       {HTML: "{{if}}"},
		"unknown key":  {HTML: "{{.nope}}"},
		"unknown func": {HTML: "{{nope}}"},
		"endless":      {HTML: "{{range 1000000000}}aaaaaaaaaa{{end}}"},
		"bad key":      {Fields: domain.TemplateFields{{Key: "Judul Besar", Type: "text"}}},
		"reserved":     {Fields: domain.TemplateFields{{Key: "whatsapp", Type: "text"}}},
		"duplicate":    {Fields: domain.TemplateFields{text, text}},
		"no columns":   {Fields: domain.TemplateFields{{Key: "rows", Type: "list"}}},
		"nested list":  {Fields: domain.TemplateFields{{Key: "rows", Type: "list", Columns: []domain.TemplateField{{Key: "a", Type: "list", Columns: []domain.TemplateField{text}}}}}},
	} {
		if err := Validate(&tpl); err == nil {
			t.Errorf("%s must be refused", name)
		}
	}
	if err := Validate(&domain.SiteTemplate{HTML: "<h1>{{.site_name}} {{.title}}</h1>", Fields: domain.TemplateFields{text}}); err != nil {
		t.Fatal(err)
	}
}
