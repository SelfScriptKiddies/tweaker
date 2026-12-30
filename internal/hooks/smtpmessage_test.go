package hooks

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
)

func nestedMultipartMessage(levels int) []byte {
	var b strings.Builder
	b.WriteString("Content-Type: multipart/mixed; boundary=\"b1\"\r\n\r\n")
	for i := 1; i <= levels; i++ {
		fmt.Fprintf(&b, "--b%d\r\n", i)
		if i < levels {
			fmt.Fprintf(&b, "Content-Type: multipart/mixed; boundary=\"b%d\"\r\n\r\n", i+1)
			continue
		}
		b.WriteString("Content-Type: text/plain; charset=utf-8\r\n\r\n")
		b.WriteString("deep text\r\n")
	}
	for i := levels; i >= 1; i-- {
		fmt.Fprintf(&b, "--b%d--\r\n", i)
	}
	return []byte(b.String())
}

func TestParseMessage(t *testing.T) {
	t.Run("multipart alternative", func(t *testing.T) {
		raw := []byte(strings.Join([]string{
			"From: =?UTF-8?Q?R=C3=A9sum=C3=A9?= <sender@example.com>",
			"To: =?UTF-8?Q?Jos=C3=A9?= <to@example.com>",
			"Cc: =?UTF-8?Q?Copie?= <cc@example.com>",
			"Subject: =?UTF-8?Q?R=C3=A9sum=C3=A9?=",
			"Date: Mon, 29 Dec 2026 10:00:00 +0000",
			"Message-ID: <abc123@example.com>",
			"MIME-Version: 1.0",
			`Content-Type: multipart/mixed; boundary="outer"`,
			"",
			"--outer",
			`Content-Type: multipart/alternative; boundary="inner"`,
			"",
			"--inner",
			"Content-Type: text/plain; charset=utf-8",
			"Content-Transfer-Encoding: quoted-printable",
			"",
			"Bonjour=20caf=C3=A9",
			"--inner",
			"Content-Type: text/html; charset=utf-8",
			"",
			"<p>Bonjour</p>",
			"--inner--",
			"--outer",
			"Content-Type: text/plain; charset=utf-8",
			`Content-Disposition: attachment; filename="report.txt"`,
			"",
			"hello world",
			"--outer--",
			"",
		}, "\r\n"))

		got, err := parseMessage(raw, 64<<10)
		if err != nil {
			t.Fatalf("parseMessage = %v", err)
		}
		if got.Subject != "R\xc3\xa9sum\xc3\xa9" {
			t.Errorf("Subject = %q", got.Subject)
		}
		if got.From != "R\xc3\xa9sum\xc3\xa9 <sender@example.com>" {
			t.Errorf("From = %q", got.From)
		}
		if len(got.To) != 1 || got.To[0] != "Jos\xc3\xa9 <to@example.com>" {
			t.Errorf("To = %v", got.To)
		}
		if len(got.Cc) != 1 || got.Cc[0] != "Copie <cc@example.com>" {
			t.Errorf("Cc = %v", got.Cc)
		}
		if got.Date != "Mon, 29 Dec 2026 10:00:00 +0000" {
			t.Errorf("Date = %q", got.Date)
		}
		if got.MessageID != "<abc123@example.com>" {
			t.Errorf("MessageID = %q", got.MessageID)
		}
		if len(got.Parts) != 3 {
			t.Fatalf("Parts = %+v", got.Parts)
		}
		wantParts := []struct {
			mediaType string
			filename  string
			size      int64
		}{
			{"text/plain", "", 0},
			{"text/html", "", 0},
			{"text/plain", "report.txt", 11},
		}
		for i, want := range wantParts {
			p := got.Parts[i]
			if p.Type != want.mediaType || p.Filename != want.filename {
				t.Errorf("part %d = %+v, want type %q filename %q", i, p, want.mediaType, want.filename)
			}
			if want.size != 0 && p.Size != want.size {
				t.Errorf("part %d size = %d, want %d", i, p.Size, want.size)
			}
		}
		if got.Text != "Bonjour caf\xc3\xa9" {
			t.Errorf("Text = %q", got.Text)
		}
	})

	t.Run("unknown charset subject stays raw", func(t *testing.T) {
		raw := []byte("Subject: =?ISO-8859-1?Q?Caf=E9?=\r\n\r\nbody\r\n")
		got, err := parseMessage(raw, 64<<10)
		if err != nil {
			t.Fatalf("parseMessage = %v", err)
		}
		if got.Subject != "=?ISO-8859-1?Q?Caf=E9?=" {
			t.Errorf("Subject = %q", got.Subject)
		}
	})

	t.Run("nested multipart three levels deep", func(t *testing.T) {
		got, err := parseMessage(nestedMultipartMessage(3), 64<<10)
		if err != nil {
			t.Fatalf("parseMessage = %v", err)
		}
		if got.Text != "deep text" {
			t.Errorf("Text = %q", got.Text)
		}
	})

	t.Run("depth limit", func(t *testing.T) {
		got, err := parseMessage(nestedMultipartMessage(11), 64<<10)
		if err == nil || !strings.Contains(err.Error(), "mime depth limit exceeded") {
			t.Fatalf("parseMessage error = %v, want depth limit", err)
		}
		if got != nil && got.Text != "" {
			t.Errorf("Text = %q, want empty", got.Text)
		}
	})

	t.Run("parts limit", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("Content-Type: multipart/mixed; boundary=\"many\"\r\n\r\n")
		for i := 0; i < 51; i++ {
			fmt.Fprintf(&b, "--many\r\nContent-Type: text/plain\r\n\r\npart %d\r\n", i)
		}
		b.WriteString("--many--\r\n")
		got, err := parseMessage([]byte(b.String()), 64<<10)
		if err == nil || !strings.Contains(err.Error(), "mime parts limit exceeded") {
			t.Fatalf("parseMessage error = %v, want parts limit", err)
		}
		if got == nil || len(got.Parts) != 50 {
			t.Fatalf("Parts = %v, want 50 entries", got)
		}
	})

	t.Run("text cut to maxText", func(t *testing.T) {
		raw := []byte("Content-Type: text/plain\r\n\r\n" + strings.Repeat("a", 200))
		got, err := parseMessage(raw, 64)
		if err != nil {
			t.Fatalf("parseMessage = %v", err)
		}
		if len(got.Text) != 64 {
			t.Fatalf("len(Text) = %d, want 64", len(got.Text))
		}
	})

	t.Run("not a message", func(t *testing.T) {
		got, err := parseMessage([]byte("not a message"), 64<<10)
		if err == nil {
			t.Fatal("parseMessage accepted a malformed message")
		}
		if got != nil {
			t.Fatalf("parseMessage = %+v, want nil", got)
		}
	})

	t.Run("base64 text", func(t *testing.T) {
		body := base64.StdEncoding.EncodeToString([]byte("base64 text"))
		raw := []byte("Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: base64\r\n\r\n" + body + "\r\n")
		got, err := parseMessage(raw, 64<<10)
		if err != nil {
			t.Fatalf("parseMessage = %v", err)
		}
		if got.Text != "base64 text" {
			t.Fatalf("Text = %q", got.Text)
		}
	})

	t.Run("nested base64 text", func(t *testing.T) {
		text := "nested base64 text"
		body := base64.StdEncoding.EncodeToString([]byte(text))
		raw := []byte(strings.Join([]string{
			"MIME-Version: 1.0",
			`Content-Type: multipart/alternative; boundary="alt"`,
			"",
			"--alt",
			"Content-Type: text/plain; charset=utf-8",
			"Content-Transfer-Encoding: base64",
			"",
			body,
			"--alt--",
			"",
		}, "\r\n"))
		got, err := parseMessage(raw, 64<<10)
		if err != nil {
			t.Fatalf("parseMessage = %v", err)
		}
		if got.Text != text {
			t.Fatalf("Text = %q, want %q", got.Text, text)
		}
		if len(got.Parts) != 1 || got.Parts[0].Size != int64(len(text)) {
			t.Fatalf("Parts = %+v, want one part of size %d", got.Parts, len(text))
		}
	})

	t.Run("subject over header cap", func(t *testing.T) {
		word := "=?UTF-8?Q?a?="
		subject := strings.Repeat(word, (16<<10)/len(word)+1)
		raw := []byte("Subject: " + subject + "\r\n\r\nbody\r\n")
		got, err := parseMessage(raw, 64<<10)
		if err != nil {
			t.Fatalf("parseMessage = %v", err)
		}
		want := truncateRunes(subject, maxSubjectBytes)
		if got.Subject != want || !strings.HasPrefix(got.Subject, word) {
			t.Fatalf("Subject = %q, want the raw over-cap value cut at the subject cap %q", got.Subject, want)
		}
	})

	t.Run("header caps", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("From: " + strings.Repeat("f", 2000) + "\r\n")
		b.WriteString("Date: " + strings.Repeat("d", 2000) + "\r\n")
		b.WriteString("Message-ID: <" + strings.Repeat("m", 2000) + ">\r\n")
		b.WriteString("Subject: " + strings.Repeat("s", 2000) + "\r\n")
		b.WriteString("To: " + strings.Repeat("t", 2000) + "\r\n")
		b.WriteString("Cc: " + strings.Repeat("c", 2000) + "\r\n")
		for i := 0; i < 59; i++ {
			fmt.Fprintf(&b, "Cc: cc%d@example.com\r\n", i)
		}
		for i := 0; i < 59; i++ {
			fmt.Fprintf(&b, "To: user%d@example.com\r\n", i)
		}
		b.WriteString("\r\nbody\r\n")
		got, err := parseMessage([]byte(b.String()), 64<<10)
		if err != nil {
			t.Fatalf("parseMessage = %v", err)
		}
		if len(got.To) != maxAddressEntries || len(got.Cc) != maxAddressEntries {
			t.Fatalf("To = %d, Cc = %d, want %d each", len(got.To), len(got.Cc), maxAddressEntries)
		}
		if len(got.From) >= 1040 || !strings.HasSuffix(got.From, truncatedMarker) {
			t.Fatalf("From len = %d", len(got.From))
		}
		if len(got.To[0]) >= 530 || !strings.HasSuffix(got.To[0], truncatedMarker) {
			t.Fatalf("first To len = %d", len(got.To[0]))
		}
		if len(got.Cc[0]) >= 530 || !strings.HasSuffix(got.Cc[0], truncatedMarker) {
			t.Fatalf("first Cc len = %d", len(got.Cc[0]))
		}
		if len(got.Date) >= 1100 || !strings.HasSuffix(got.Date, truncatedMarker) {
			t.Fatalf("Date len = %d, tail = %q", len(got.Date), got.Date[len(got.Date)-len(truncatedMarker):])
		}
		if len(got.MessageID) >= 1100 || !strings.HasSuffix(got.MessageID, truncatedMarker) {
			t.Fatalf("MessageID len = %d", len(got.MessageID))
		}
		if len(got.Subject) >= 320 || !strings.HasSuffix(got.Subject, truncatedMarker) {
			t.Fatalf("Subject len = %d", len(got.Subject))
		}
	})

	t.Run("part type cap", func(t *testing.T) {
		raw := []byte(foldedHeader("Content-Type", '<', 1<<20) + "\r\nbody\r\n")
		got, err := parseMessage(raw, 64<<10)
		if err != nil {
			t.Fatalf("parseMessage = %v", err)
		}
		if len(got.Parts) != 1 || len(got.Parts[0].Type) >= 270 ||
			!strings.HasSuffix(got.Parts[0].Type, truncatedMarker) {
			t.Fatalf("Parts = %+v", got.Parts)
		}
	})

	t.Run("part filename cap", func(t *testing.T) {
		raw := []byte("Content-Type: text/plain; name=\"" + strings.Repeat("n", 2000) + "\"\r\n\r\nbody\r\n")
		got, err := parseMessage(raw, 64<<10)
		if err != nil {
			t.Fatalf("parseMessage = %v", err)
		}
		if len(got.Parts) != 1 || len(got.Parts[0].Filename) >= 1040 ||
			!strings.HasSuffix(got.Parts[0].Filename, truncatedMarker) {
			t.Fatalf("Parts = %+v", got.Parts)
		}
	})

	t.Run("mixed encoded word charsets", func(t *testing.T) {
		raw := []byte("Subject: =?UTF-8?Q?ok?= =?ISO-8859-1?Q?caf=E9?= =?UTF-8?Q?fine?=\r\n\r\nbody\r\n")
		got, err := parseMessage(raw, 64<<10)
		if err != nil {
			t.Fatalf("parseMessage = %v", err)
		}
		want := "ok =?ISO-8859-1?Q?caf=E9?= fine"
		if got.Subject != want {
			t.Fatalf("Subject = %q, want %q", got.Subject, want)
		}
	})

	t.Run("unsupported charset inside word", func(t *testing.T) {
		raw := []byte("Subject: =?UTF-8?Q?x=?ISO-8859-1?Q?caf=E9?=\r\n\r\nbody\r\n")
		got, err := parseMessage(raw, 64<<10)
		if err != nil {
			t.Fatalf("parseMessage = %v", err)
		}
		want := "=?UTF-8?Q?x=?ISO-8859-1?Q?caf=E9?="
		if got.Subject != want {
			t.Fatalf("Subject = %q, want %q", got.Subject, want)
		}
	})

	t.Run("corrupt root base64 keeps decoded bytes", func(t *testing.T) {
		raw := []byte("Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: base64\r\n\r\naGVs!\r\n")
		got, err := parseMessage(raw, 64<<10)
		if err != nil {
			t.Fatalf("parseMessage = %v", err)
		}
		if len(got.Parts) != 1 || got.Parts[0].Size != 3 {
			t.Fatalf("Parts = %+v, want one part of size 3", got.Parts)
		}
		if got.Text != "hel" {
			t.Fatalf("Text = %q, want %q", got.Text, "hel")
		}
	})

	t.Run("empty multipart boundary", func(t *testing.T) {
		raw := []byte("Content-Type: multipart/mixed; boundary=\"\"\r\n\r\n--\r\n")
		if _, err := parseMessage(raw, 64<<10); err == nil {
			t.Fatal("parseMessage accepted an empty multipart boundary")
		}
	})

	t.Run("sanitized decoded header", func(t *testing.T) {
		encoded := base64.StdEncoding.EncodeToString([]byte("a\rb\nc\x00d"))
		raw := []byte("Subject: =?UTF-8?B?" + encoded + "?=\r\n\r\nbody\r\n")
		got, err := parseMessage(raw, 64<<10)
		if err != nil {
			t.Fatalf("parseMessage = %v", err)
		}
		if got.Subject != "a b cd" {
			t.Fatalf("Subject = %q, want %q", got.Subject, "a b cd")
		}
	})

	t.Run("large part size", func(t *testing.T) {
		raw := []byte("Content-Type: application/octet-stream\r\n\r\n" + strings.Repeat("x", 102400))
		got, err := parseMessage(raw, 64<<10)
		if err != nil {
			t.Fatalf("parseMessage = %v", err)
		}
		if len(got.Parts) != 1 || got.Parts[0].Size != 102400 {
			t.Fatalf("Parts = %+v, want one part of size 102400", got.Parts)
		}
	})
}

func TestTruncateRunes(t *testing.T) {
	if got := truncateRunes("hello", 5); got != "hello" {
		t.Fatalf("exact fit = %q", got)
	}
	if got := truncateRunes("hello", 10); got != "hello" {
		t.Fatalf("within limit = %q", got)
	}
	got := truncateRunes("a\xc3\xa9b", 2)
	if got != "a"+truncatedMarker {
		t.Fatalf("boundary = %q", got)
	}
	got = truncateRunes("a\xc3\xa9b", 3)
	if got != "a\xc3\xa9"+truncatedMarker {
		t.Fatalf("rune fit = %q", got)
	}
	if !strings.HasSuffix(got, truncatedMarker) {
		t.Fatalf("missing marker in %q", got)
	}
}
