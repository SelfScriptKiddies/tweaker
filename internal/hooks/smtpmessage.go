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
)

const mimeDepthLimit = 10
const mimePartsLimit = 50
const maxPartBytes = 64 << 10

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
		Subject:   decodeHeader(dec, header.Get("Subject")),
		From:      decodeHeader(dec, header.Get("From")),
		To:        decodeHeaders(dec, header.Values("To")),
		Cc:        decodeHeaders(dec, header.Values("Cc")),
		Date:      header.Get("Date"),
		MessageID: header.Get("Message-ID"),
		Parts:     []MessagePart{},
	}
	if maxText < 0 {
		maxText = 0
	}
	walker := bodyWalker{parsed: parsed, maxText: maxText}
	// multipart.Part.Read applies the transfer encoding; mail.Message.Body does not.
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
	if !headerCharsetsSupported(value) {
		return value
	}
	decoded, err := dec.DecodeHeader(value)
	if err != nil {
		return value
	}
	return decoded
}

// mime.WordDecoder decodes ISO-8859-1 without consulting CharsetReader, so
// reject unsupported charsets before calling it.
func headerCharsetsSupported(value string) bool {
	for i := 0; ; {
		start := strings.Index(value[i:], "=?")
		if start < 0 {
			return true
		}
		start += i
		rest := value[start+2:]
		q := strings.IndexByte(rest, '?')
		if q < 0 {
			return true
		}
		charset := rest[:q]
		tail := rest[q+1:]
		if len(tail) >= 2 && tail[1] == '?' {
			encoding := tail[0]
			if encoding == 'B' || encoding == 'b' || encoding == 'Q' || encoding == 'q' {
				if end := strings.Index(tail[2:], "?="); end >= 0 {
					switch strings.ToLower(charset) {
					case "utf-8", "us-ascii":
					default:
						return false
					}
					i = start + 2 + q + 1 + 2 + end + 2
					continue
				}
			}
		}
		i = start + 2
	}
}

func decodeHeaders(dec *mime.WordDecoder, values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		out = append(out, decodeHeader(dec, value))
	}
	return out
}

func (w *bodyWalker) walk(header textproto.MIMEHeader, body io.Reader, depth int, bodyDecoded bool) error {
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
	if !bodyDecoded {
		body = transferDecoded(header.Get("Content-Transfer-Encoding"), body)
	}
	data, err := io.ReadAll(io.LimitReader(body, maxPartBytes))
	if err != nil {
		return err
	}
	filename := partFilename(header, params)
	w.parsed.Parts = append(w.parsed.Parts, MessagePart{
		Type:     mediaType,
		Filename: filename,
		Size:     int64(len(data)),
	})
	if !w.haveText && mediaType == "text/plain" && filename == "" {
		w.haveText = true
		text := data
		if int64(len(text)) > w.maxText {
			text = text[:w.maxText]
		}
		w.parsed.Text = string(text)
	}
	return nil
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

func transferDecoded(encoding string, body io.Reader) io.Reader {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, body)
	case "quoted-printable":
		return quotedprintable.NewReader(body)
	}
	return body
}
