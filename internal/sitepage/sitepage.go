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
	maxRows     = 500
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

// retired lists earlier versions of the built-in templates: the SHA-256 of the
// page, its place in Builtin, and the texts that changed with it.
var retired = []struct {
	hash                    string
	builtin                 int
	sampleName, description string
}{
	{"725ac0946051c6f4e9b3b87732f8461e3c2a10c4d2374f74bd795ef5d4f1f9b1", 2, "Warung Kopi Pojok", "Daftar menu makanan dan minuman, jam buka, lokasi, dan tombol reservasi lewat WhatsApp."},
	{"5e5cf9a83e58e5d4fffce6b0b3afd6a8748081db16ee304dd9b2975cd3719912", 0, "Karya Kayu Jepara", "Profil usaha satu halaman: layanan, cerita usaha, jam buka, alamat, dan tombol WhatsApp."},
	{"41a46d0b54b76b1864e0e4b7531d69d4fc8b39da8bfc1abeced3391ff6999763", 1, "Tenun Lestari", "Daftar produk lengkap dengan harga. Tombol pesan membuka WhatsApp dengan nama produk yang sudah terisi."},
	{"325d6225732866ac23a422635d914a53c0d366c05a446dd9479deb430e834967", 2, "Kedai Sore", "Daftar menu makanan dan minuman, jam buka, lokasi, dan tombol reservasi lewat WhatsApp."},
}

// Upgrade gives a built-in page that nobody has edited the current design, and
// reports whether it did. Fields keep the texts they have, and no field goes
// away, so content that clients filled in keeps working.
func Upgrade(t *domain.SiteTemplate, builtin []BuiltinTemplate) bool {
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(t.HTML)))
	for _, old := range retired {
		if old.hash != hash {
			continue
		}
		current, next := builtin[old.builtin], *t
		fields, ok := mergeFields(t.Fields, current.Fields)
		if !ok {
			return false
		}
		next.HTML, next.Fields = current.HTML, fields
		if t.SampleName == old.sampleName {
			next.SampleName, next.Sample = current.SampleName, current.Sample
		}
		if t.Description == old.description {
			next.Description = current.Description
		}
		if Validate(&next) != nil {
			return false
		}
		*t = next
		return true
	}
	return false
}

// mergeFields refuses when a stored field has no place on the new page.
func mergeFields(stored, current domain.TemplateFields) (domain.TemplateFields, bool) {
	out := slices.Clone(current)
	for _, f := range stored {
		i := slices.IndexFunc(out, func(c domain.TemplateField) bool { return c.Key == f.Key && c.Type == f.Type })
		if i < 0 {
			return nil, false
		}
		columns, ok := mergeFields(f.Columns, out[i].Columns)
		if !ok {
			return nil, false
		}
		out[i].Label, out[i].Hint, out[i].Columns = f.Label, f.Hint, columns
	}
	return out, true
}

//go:embed builtin
var builtin embed.FS

// BuiltinTemplate is a template that comes with the API. Its slug is the name of
// its files, and records that an installation has received it.
type BuiltinTemplate struct {
	domain.SiteTemplate
	Slug string
}

// Builtin returns the templates that every installation receives once. The first
// two replace the pages of sites ordered before templates were editable.
func Builtin() ([]BuiltinTemplate, error) {
	var out []BuiltinTemplate
	for _, name := range []string{
		"company-profile", "product-catalog", "cafe-restaurant",
		"wedding-invitation", "salon-barbershop", "villa-homestay", "property", "course", "portfolio",
	} {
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
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		out = append(out, BuiltinTemplate{t, name})
	}
	return out, nil
}
