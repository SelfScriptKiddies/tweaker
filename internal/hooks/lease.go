package hooks

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime"
	"path/filepath"
	"strings"
	"time"
)

type Header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type Response struct {
	Status  int      `json:"status"`
	DelayMS int      `json:"delay_ms"`
	Headers []Header `json:"headers"`
	Body    string   `json:"body"`
	File    string   `json:"file,omitempty"`
}

type Route struct {
	Path     string   `json:"path"`
	Response Response `json:"response"`
}

type Lease struct {
	Label    string    `json:"label"`
	Created  time.Time `json:"created_at"`
	Revision uint64    `json:"revision"`
	CORS     bool      `json:"cors"`
	Default  Response  `json:"default"`
	Routes   []Route   `json:"routes"`
	TXT      []string  `json:"txt"`
}

type ZoneTXT struct {
	Name   string   `json:"name"`
	Values []string `json:"values"`
}

type Zone struct {
	Revision uint64    `json:"revision"`
	TXT      []ZoneTXT `json:"txt"`
}

type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

type ValidationErrors []FieldError

func (v ValidationErrors) Error() string {
	parts := make([]string, len(v))
	for i, fe := range v {
		parts[i] = fe.Field + ": " + fe.Message
	}
	return strings.Join(parts, "; ")
}

func NormalizeLabel(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

func ValidateLabel(label string, reserved ...string) error {
	label = NormalizeLabel(label)
	invalid := func(msg string) error {
		return ValidationErrors{{Field: "label", Message: msg}}
	}
	if len(label) == 0 || len(label) > 63 {
		return invalid("label must be 1 to 63 characters")
	}
	if label[0] == '-' || label[len(label)-1] == '-' {
		return invalid("label must start and end with a letter or digit")
	}
	for i := 0; i < len(label); i++ {
		c := label[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
			return invalid("label may contain only letters, digits and hyphens")
		}
	}
	if label == "mx" || label == "www" {
		return invalid("label is reserved")
	}
	for _, r := range reserved {
		if label == NormalizeLabel(r) {
			return invalid("label is reserved")
		}
	}
	return nil
}

func RandomLabel() (string, error) {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func isToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
			continue
		}
		switch c {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		}
		return false
	}
	return true
}

var forbiddenHeaders = map[string]bool{
	"connection":          true,
	"keep-alive":          true,
	"transfer-encoding":   true,
	"upgrade":             true,
	"te":                  true,
	"trailer":             true,
	"proxy-authenticate":  true,
	"proxy-authorization": true,
	"content-length":      true,
}

const maxBodyBytes = 256 << 10

func validateResponse(prefix string, r Response) ValidationErrors {
	var errs ValidationErrors
	add := func(field, msg string) {
		errs = append(errs, FieldError{Field: field, Message: msg})
	}
	if r.Status < 200 || r.Status > 599 {
		add(prefix+".status", "status must be between 200 and 599")
	}
	if r.DelayMS < 0 || r.DelayMS > 10000 {
		add(prefix+".delay_ms", "delay must be between 0 and 10000 ms")
	}
	if len(r.Headers) > 32 {
		add(prefix+".headers", "too many headers")
	}
	seen := make(map[string]bool, len(r.Headers))
	contentType := ""
	for i, h := range r.Headers {
		nameField := fmt.Sprintf("%s.headers[%d].name", prefix, i)
		valueField := fmt.Sprintf("%s.headers[%d].value", prefix, i)
		lower := strings.ToLower(h.Name)
		if !isToken(h.Name) {
			add(nameField, "header name must be a valid token")
		} else if forbiddenHeaders[lower] {
			add(nameField, "header is not allowed")
		} else if seen[lower] {
			add(nameField, "duplicate header name")
		}
		seen[lower] = true
		if lower == "content-type" && contentType == "" {
			contentType = h.Value
		}
		if hasControlChars(h.Value) {
			add(valueField, "must not contain control characters")
		}
		if lower == "content-type" {
			if _, _, err := mime.ParseMediaType(h.Value); err != nil {
				add(valueField, "content type cannot be parsed")
			}
		}
	}
	bodyField := prefix + ".body"
	if r.File != "" {
		if !validFilePath(r.File) {
			add(prefix+".file", "file path must be a relative path without . or .. segments")
		}
		if r.Status != 200 {
			add(prefix+".status", "status must be 200 for a file response")
		}
		if r.Body != "" {
			add(bodyField, "body must be empty for a file response")
		}
	} else if len(r.Body) > maxBodyBytes {
		add(bodyField, "body must be at most 256 KiB")
	} else if r.Body != "" && isJSONContentType(contentType) && !json.Valid([]byte(r.Body)) {
		add(bodyField, "body must be valid JSON")
	}
	return errs
}

func validFilePath(p string) bool {
	if len(p) < 1 || len(p) > 512 {
		return false
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		if c < 0x20 || c == 0x7f || c == '\\' {
			return false
		}
	}
	if p == "." || filepath.Clean(p) != p {
		return false
	}
	return !strings.HasPrefix(p, "/") && p != ".." && !strings.HasPrefix(p, "../")
}

func isJSONContentType(value string) bool {
	if value == "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(value)
	if err != nil {
		return false
	}
	return mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")
}

func validRoutePath(p string) bool {
	if len(p) == 0 || len(p) > 512 || p[0] != '/' {
		return false
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		if c < 0x21 || c == 0x7f || c == '?' || c == '#' {
			return false
		}
	}
	return true
}

func hasControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 0x20 && c != '\t') || c == 0x7f {
			return true
		}
	}
	return false
}

func validTXTValue(v string) bool {
	if len(v) > 200 {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c < 0x20 || c > 0x7e || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

func (l Lease) Validate() error {
	var errs ValidationErrors
	errs = append(errs, validateResponse("default", l.Default)...)

	if len(l.Routes) > 100 {
		for i := 100; i < len(l.Routes); i++ {
			errs = append(errs, FieldError{
				Field:   fmt.Sprintf("routes[%d].path", i),
				Message: "at most 100 routes are allowed",
			})
		}
	}
	seenPaths := make(map[string]bool, len(l.Routes))
	for i, rt := range l.Routes {
		pathField := fmt.Sprintf("routes[%d].path", i)
		if !validRoutePath(rt.Path) {
			errs = append(errs, FieldError{Field: pathField, Message: "invalid route path"})
		} else if seenPaths[rt.Path] {
			errs = append(errs, FieldError{Field: pathField, Message: "duplicate route path"})
		}
		seenPaths[rt.Path] = true
		errs = append(errs, validateResponse(fmt.Sprintf("routes[%d].response", i), rt.Response)...)
	}

	if len(l.TXT) > 10 {
		for i := 10; i < len(l.TXT); i++ {
			errs = append(errs, FieldError{
				Field:   fmt.Sprintf("txt[%d]", i),
				Message: "at most 10 TXT strings are allowed",
			})
		}
	}
	for i, v := range l.TXT {
		if !validTXTValue(v) {
			errs = append(errs, FieldError{
				Field:   fmt.Sprintf("txt[%d]", i),
				Message: "must be at most 200 bytes of ASCII text without control characters",
			})
		}
	}

	if len(errs) == 0 {
		return nil
	}
	return errs
}

func validZoneName(name string) bool {
	if len(name) == 0 || len(name) > 63 || name[0] != '_' {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func (z Zone) Validate() error {
	var errs ValidationErrors
	if len(z.TXT) > 10 {
		for i := 10; i < len(z.TXT); i++ {
			errs = append(errs, FieldError{
				Field:   fmt.Sprintf("txt[%d].name", i),
				Message: "at most 10 entries are allowed",
			})
		}
	}
	seenNames := make(map[string]bool, len(z.TXT))
	for i, entry := range z.TXT {
		nameField := fmt.Sprintf("txt[%d].name", i)
		lowerName := strings.ToLower(entry.Name)
		if !validZoneName(entry.Name) {
			errs = append(errs, FieldError{Field: nameField, Message: "invalid TXT entry name"})
		} else if seenNames[lowerName] {
			errs = append(errs, FieldError{Field: nameField, Message: "duplicate TXT entry name"})
		}
		seenNames[lowerName] = true

		if len(entry.Values) > 5 {
			for j := 5; j < len(entry.Values); j++ {
				errs = append(errs, FieldError{
					Field:   fmt.Sprintf("txt[%d].values[%d]", i, j),
					Message: "at most 5 values are allowed",
				})
			}
		}
		for j, v := range entry.Values {
			if !validTXTValue(v) {
				errs = append(errs, FieldError{
					Field:   fmt.Sprintf("txt[%d].values[%d]", i, j),
					Message: "must be at most 200 bytes of ASCII text without control characters",
				})
			}
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return errs
}
