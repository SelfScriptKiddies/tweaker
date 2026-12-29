package hooks

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"strings"
	"unicode/utf8"
)

const mimeDepthLimit = 10
const mimePartsLimit = 50
const maxHeaderBytes = 8 << 10
const maxSubjectBytes = 300
const maxAddressEntries = 50
const truncatedMarker = " [truncated]"

var (
	errMIMEDepthLimit = errors.New("mime depth limit exceeded")
	errMIMEPartsLimit = errors.New("mime parts limit exceeded")
)

type MessagePart struct {
	Type     string `json:"type"`
	Filename string `json:"filename,omitempty"`
	Size     int64  `json:"size"`
}

type ParsedMessage struct {
	Subject   string        `json:"subject"`
	From      string        `json:"from"`
	To        []string      `json:"to"`
	Cc        []string      `json:"cc"`
	Date      string        `json:"date"`
	MessageID string        `json:"message_id"`
	Parts     []MessagePart `json:"parts"`
	Text      string        `json:"text,omitempty"`
}

type bodyWalker struct {
	parsed   *ParsedMessage
	maxText  int64
	haveText bool
}

func parseMessage(raw []byte, maxText int64) (*ParsedMessage, error) {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	dec := &mime.WordDecoder{CharsetReader: messageCharsetReader}
	header := textproto.MIMEHeader(msg.Header)
	parsed := &ParsedMessage{
		Subject:   truncateRunes(decodeHeader(dec, header.Get("Subject")), maxSubjectBytes),
		From:      truncateRunes(decodeHeader(dec, header.Get("From")), 1024),
		To:        decodeHeaders(dec, header.Values("To"), maxAddressEntries),
		Cc:        decodeHeaders(dec, header.Values("Cc"), maxAddressEntries),
		Date:      truncateRunes(header.Get("Date"), 1024),
		MessageID: truncateRunes(header.Get("Message-ID"), 1024),
		Parts:     []MessagePart{},
	}
	if maxText < 0 {
		maxText = 0
	}
	walker := bodyWalker{parsed: parsed, maxText: maxText}
	// multipart.Part.Read already decodes quoted-printable; base64 is wrapped in leafReader.
	if err := walker.walk(header, msg.Body, 0, false); err != nil {
		return parsed, err
	}
	return parsed, nil
}

func messageCharsetReader(charset string, input io.Reader) (io.Reader, error) {
	switch strings.ToLower(charset) {
	case "utf-8", "us-ascii":
		return input, nil
	}
	return nil, errors.New("unsupported charset")
}

func decodeHeader(dec *mime.WordDecoder, value string) string {
	if value == "" {
		return ""
	}
	if len(value) > maxHeaderBytes {
		return value
	}
	var out strings.Builder
	out.Grow(len(value))
	rest := value
	for {
		start := strings.Index(rest, "=?")
		if start < 0 {
			out.WriteString(rest)
			break
		}
		out.WriteString(rest[:start])
		rest = rest[start:]
		charset, end := scanEncodedWord(rest)
		if end < 0 {
			out.WriteString(rest)
			break
		}
		if end == 0 {
			out.WriteString("=?")
			rest = rest[2:]
			continue
		}
		word := rest[:end]
		switch strings.ToLower(charset) {
		case "utf-8", "us-ascii":
			decoded, err := dec.Decode(word)
			if err != nil {
				out.WriteString(word)
			} else {
				out.WriteString(decoded)
			}
		default:
			out.WriteString(word)
		}
		rest = rest[end:]
	}
	return sanitizeHeaderValue(out.String())
}

func scanEncodedWord(s string) (string, int) {
	q := strings.IndexByte(s[2:], '?')
	if q < 0 {
		return "", -1
	}
	if q == 0 {
		return "", 0
	}
	charset := s[2 : 2+q]
	encIdx := 2 + q + 1
	if encIdx+1 >= len(s) || s[encIdx+1] != '?' {
		return "", 0
	}
	switch s[encIdx] {
	case 'B', 'b', 'Q', 'q':
	default:
		return "", 0
	}
	rel := strings.Index(s[encIdx+2:], "?=")
	if rel < 0 {
		return "", -1
	}
	return charset, encIdx + 2 + rel + 2
}

func sanitizeHeaderValue(value string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case '\r', '\n':
			return ' '
		case 0:
			return -1
		}
		return r
	}, value)
}

func decodeHeaders(dec *mime.WordDecoder, values []string, max int) []string {
	if len(values) > max {
		values = values[:max]
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		out = append(out, truncateRunes(decodeHeader(dec, value), 512))
	}
	return out
}

func truncateRunes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	if max < 0 {
		max = 0
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + truncatedMarker
}

func (w *bodyWalker) walk(header textproto.MIMEHeader, body io.Reader, depth int, fromPart bool) error {
	mediaType, params := parseContentType(header.Get("Content-Type"))
	if strings.HasPrefix(mediaType, "multipart/") {
		if depth >= mimeDepthLimit {
			return errMIMEDepthLimit
		}
		reader := multipart.NewReader(body, params["boundary"])
		for {
			part, err := reader.NextPart()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			if err := w.walk(part.Header, part, depth+1, true); err != nil {
				return err
			}
		}
	}
	if len(w.parsed.Parts) >= mimePartsLimit {
		return errMIMEPartsLimit
	}
	reader := leafReader(header.Get("Content-Transfer-Encoding"), body, fromPart)
	filename := truncateRunes(partFilename(header, params), 1024)
	capture := !w.haveText && mediaType == "text/plain" && filename == ""
	var keepMax int64
	if capture {
		keepMax = w.maxText
	}
	data, size := drainPart(reader, keepMax)
	w.parsed.Parts = append(w.parsed.Parts, MessagePart{
		Type:     truncateRunes(mediaType, 256),
		Filename: filename,
		Size:     size,
	})
	if capture {
		w.haveText = true
		w.parsed.Text = string(data)
	}
	return nil
}

func drainPart(r io.Reader, keepMax int64) ([]byte, int64) {
	var kept []byte
	var size int64
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			size += int64(n)
			if keepMax > 0 {
				take := int64(n)
				if take > keepMax {
					take = keepMax
				}
				kept = append(kept, buf[:take]...)
				keepMax -= take
			}
		}
		if err != nil {
			break
		}
	}
	return kept, size
}

func parseContentType(value string) (string, map[string]string) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "text/plain", nil
	}
	mediaType, params, err := mime.ParseMediaType(value)
	if err != nil {
		if i := strings.IndexByte(value, ';'); i >= 0 {
			value = value[:i]
		}
		return strings.ToLower(strings.TrimSpace(value)), nil
	}
	return mediaType, params
}

func partFilename(header textproto.MIMEHeader, params map[string]string) string {
	if disposition := header.Get("Content-Disposition"); disposition != "" {
		if _, dispParams, err := mime.ParseMediaType(disposition); err == nil {
			if filename := dispParams["filename"]; filename != "" {
				return filename
			}
		}
	}
	return params["name"]
}

func leafReader(encoding string, body io.Reader, fromPart bool) io.Reader {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, body)
	case "quoted-printable":
		if !fromPart {
			return quotedprintable.NewReader(body)
		}
	}
	return body
}
