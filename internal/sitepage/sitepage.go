// Package sitepage turns a site template and a client's content into a page.
package sitepage

import (
	"crypto/sha256"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

const (
	maxText     = 200
	maxTextarea = 5000
	maxURL      = 2000
	maxRows     = 100
	maxOutput   = 5 << 20

	// Keys every template can use besides its own fields.
	keySiteName = "site_name"
	keyWhatsApp = "whatsapp"
)

// PhotoPrefix comes before the name of an uploaded photo, both in the content
// and in the address on the client's site.
const PhotoPrefix = "/photos/"

var (
	photoPattern = regexp.MustCompile(`^[A-Z2-7]{26}\.(jpg|png)$`)
	keyPattern   = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

// IsPhotoName keeps other files out of reach.
func IsPhotoName(name string) bool { return photoPattern.MatchString(name) }

// Photos lists the uploaded photos in cleaned content.
func Photos(fields domain.TemplateFields, content domain.Content) []string {
	out := []string{}
	for _, f := range fields {
		switch value := content[f.Key].(type) {
		case string:
			if name, uploaded := strings.CutPrefix(value, PhotoPrefix); f.Type == domain.FieldImage && uploaded && !slices.Contains(out, name) {
				out = append(out, name)
			}
		case []any:
			for _, item := range value {
				row, _ := item.(map[string]any)
				for _, name := range Photos(f.Columns, row) {
					if !slices.Contains(out, name) {
						out = append(out, name)
					}
				}
			}
		}
	}
	return out
}

// Clean checks content against the fields and returns it in canonical form:
// every field present, unknown keys and empty rows dropped. Values that do not
// fit are blanked, and the first of them is reported as the error.
func Clean(fields domain.TemplateFields, in domain.Content) (domain.Content, error) {
	out := domain.Content{}
	var first error
	for _, f := range fields {
		value, err := cleanValue(f, in[f.Key])
		if err != nil && first == nil {
			first = err
		}
		out[f.Key] = value
	}
	return out, first
}

func invalid(f domain.TemplateField, why string) error {
	return domain.E(domain.KindInvalid, "invalid_content", "%s %s", f.Key, why)
}

func cleanValue(f domain.TemplateField, raw any) (any, error) {
	if f.Type == domain.FieldList {
		return cleanList(f, raw)
	}
	if raw == nil {
		return "", nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", invalid(f, "must be text")
	}
	s = strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	limit := map[string]int{domain.FieldText: maxText, domain.FieldTextarea: maxTextarea, domain.FieldURL: maxURL, domain.FieldImage: maxURL}[f.Type]
	if utf8.RuneCountInString(s) > limit {
		return "", invalid(f, "is too long")
	}
	if name, uploaded := strings.CutPrefix(s, PhotoPrefix); f.Type == domain.FieldImage && uploaded && IsPhotoName(name) {
		return s, nil
	}
	if (f.Type == domain.FieldURL || f.Type == domain.FieldImage) && s != "" {
		if u, err := url.Parse(s); err != nil || u.Scheme != "https" || u.Host == "" {
			return "", invalid(f, "must be an https:// link")
		}
	}
	return s, nil
}

func cleanList(f domain.TemplateField, raw any) (any, error) {
	rows := []any{}
	if raw == nil {
		return rows, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return rows, invalid(f, "must be a list")
	}
	if len(list) > maxRows {
		return rows, invalid(f, "has too many rows")
	}
	var first error
	for _, item := range list {
		values, ok := item.(map[string]any)
		if !ok {
			return []any{}, invalid(f, "must hold objects")
		}
		row, err := Clean(f.Columns, values)
		if err != nil && first == nil {
			first = err
		}
		for _, v := range row {
			if v != "" {
				rows = append(rows, map[string]any(row))
				break
			}
		}
	}
	return rows, first
}

// Render builds the page. Content that no longer fits an edited template is
// left blank instead of failing the site.
func Render(t domain.SiteTemplate, siteName, whatsApp string, content domain.Content) (string, error) {
	page, err := template.New("page").Option("missingkey=error").Parse(t.HTML)
	if err != nil {
		return "", err
	}
	data, _ := Clean(t.Fields, content)
	data[keySiteName], data[keyWhatsApp] = siteName, whatsApp
	out := &limitedBuffer{}
	// Keep the page small even if the template loops.
	if err := page.Execute(out, map[string]any(data)); err != nil {
		return "", err
	}
	return out.String(), nil
}

type limitedBuffer struct{ strings.Builder }

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > maxOutput {
		return 0, errors.New("the page is too large")
	}
	return b.Builder.Write(p)
}

// Preview renders the template with its sample content.
func Preview(t domain.SiteTemplate) (string, error) {
	return Render(t, t.SampleName, "6281200000000", t.Sample)
}

// Validate normalizes the sample and proves that the template renders, both
// with the sample and for a client who has not filled in anything.
func Validate(t *domain.SiteTemplate) error {
	if err := validateFields(t.Fields, false); err != nil {
		return err
	}
	var err error
	if t.Sample, err = Clean(t.Fields, t.Sample); err != nil {
		return err
	}
	if _, err = Preview(*t); err == nil {
		_, err = Render(*t, t.SampleName, "", nil)
	}
	if err != nil {
		return domain.E(domain.KindInvalid, "invalid_template", "%s", err)
	}
	return nil
}

func validateFields(fields domain.TemplateFields, nested bool) error {
	seen := map[string]bool{}
	for _, f := range fields {
		switch {
		case !keyPattern.MatchString(f.Key):
			return invalidField("%q may only use a-z, 0-9 and underscores, and must start with a letter", f.Key)
		case !nested && (f.Key == keySiteName || f.Key == keyWhatsApp):
			return invalidField("%q is filled in by Hey Cloud", f.Key)
		case seen[f.Key]:
			return invalidField("%q is used twice", f.Key)
		case f.Type == domain.FieldList && nested:
			return invalidField("%q: a list cannot hold another list", f.Key)
		case (f.Type == domain.FieldList) != (len(f.Columns) > 0):
			return invalidField("%q: only lists have columns, and they need at least one", f.Key)
		}
		seen[f.Key] = true
		if err := validateFields(f.Columns, true); err != nil {
			return err
		}
	}
	return nil
}

func invalidField(format string, args ...any) error {
	return domain.E(domain.KindInvalid, "invalid_template_field", format, args...)
}

// retiredCafe is the SHA-256 of the first café design, which was replaced.
const retiredCafe = "725ac0946051c6f4e9b3b87732f8461e3c2a10c4d2374f74bd795ef5d4f1f9b1"

// IsRetired reports a built-in page nobody has edited since it was replaced.
func IsRetired(html string) bool {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(html))) == retiredCafe
}

//go:embed builtin
var builtin embed.FS

// Builtin returns the templates a new installation starts with. The first two
// replace the pages of sites ordered before templates were editable.
func Builtin() ([]domain.SiteTemplate, error) {
	var out []domain.SiteTemplate
	for _, name := range []string{"company-profile", "product-catalog", "cafe-restaurant"} {
		meta, err := builtin.ReadFile("builtin/" + name + ".json")
		if err != nil {
			return nil, err
		}
		html, err := builtin.ReadFile("builtin/" + name + ".html")
		if err != nil {
			return nil, err
		}
		t := domain.SiteTemplate{HTML: string(html), IsActive: true}
		if err := json.Unmarshal(meta, &t); err != nil {
			return nil, err
		}
		if err := Validate(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}
