package hooks

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/SelfScriptKiddies/tweaker/internal/testutil"
	smtp "github.com/emersion/go-smtp"
	"go.uber.org/zap"
)

func startSMTPServer(t *testing.T, svc *Service, tlsConfig *tls.Config) (addr string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewSMTPServer(svc.Config(), svc, zap.NewNop(), tlsConfig)
	if err := srv.StartOn(ln); err != nil {
		ln.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := srv.Shutdown(context.Background()); err != nil {
			t.Errorf("smtp shutdown = %v", err)
		}
	})
	return ln.Addr().String()
}

func sendMail(t *testing.T, addr, helo, from string, rcpts []string, msg []byte) (rcptErrors map[string]error, dataErr error) {
	t.Helper()
	c, err := smtp.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Hello(helo); err != nil {
		t.Fatal(err)
	}
	if err := c.Mail(from, nil); err != nil {
		t.Fatal(err)
	}
	rcptErrors = map[string]error{}
	accepted := 0
	for _, to := range rcpts {
		if err := c.Rcpt(to, nil); err != nil {
			rcptErrors[to] = err
			continue
		}
		accepted++
	}
	if accepted == 0 {
		return rcptErrors, nil
	}
	w, err := c.Data()
	if err != nil {
		return rcptErrors, err
	}
	if _, err := w.Write(msg); err != nil {
		t.Fatal(err)
	}
	return rcptErrors, w.Close()
}

func smtpCode(t *testing.T, err error, want int) *smtp.SMTPError {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want SMTP %d", want)
	}
	var smtpErr *smtp.SMTPError
	if !errors.As(err, &smtpErr) {
		t.Fatalf("error = %T %v, want *smtp.SMTPError", err, err)
	}
	if smtpErr.Code != want {
		t.Fatalf("SMTP code = %d (%s), want %d", smtpErr.Code, smtpErr.Message, want)
	}
	return smtpErr
}

func readSMTPReply(t *testing.T, r *bufio.Reader) (int, string) {
	t.Helper()
	line, err := r.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if len(line) < 4 {
		t.Fatalf("short SMTP reply %q", line)
	}
	code, err := strconv.Atoi(line[:3])
	if err != nil {
		t.Fatalf("SMTP reply %q: %v", line, err)
	}
	var text strings.Builder
	text.WriteString(strings.TrimRight(line[4:], "\r\n"))
	for line[3] == '-' {
		line, err = r.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if len(line) < 4 {
			t.Fatalf("short SMTP reply %q", line)
		}
		text.WriteByte('\n')
		text.WriteString(strings.TrimRight(line[4:], "\r\n"))
	}
	return code, text.String()
}

func rawSMTPWrite(t *testing.T, conn net.Conn, text string) {
	t.Helper()
	if _, err := conn.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
}

func expectSMTPCode(t *testing.T, r *bufio.Reader, want int) string {
	t.Helper()
	code, text := readSMTPReply(t, r)
	if code != want {
		t.Fatalf("SMTP reply = %d %q, want %d", code, text, want)
	}
	return text
}

func TestSMTPServerAccepts(t *testing.T) {
	svc := testService(t)
	if _, err := svc.CreateLease("demo"); err != nil {
		t.Fatal(err)
	}
	before := len(mustList(t, svc.Store(), EventQuery{Lease: "demo"}))
	addr := startSMTPServer(t, svc, nil)

	c, err := smtp.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Hello("mail.target.example"); err != nil {
		c.Close()
		t.Fatal(err)
	}
	if ok, _ := c.Extension("AUTH"); ok {
		c.Close()
		t.Fatal("AUTH is advertised")
	}
	if ok, _ := c.Extension("STARTTLS"); ok {
		c.Close()
		t.Fatal("STARTTLS is advertised without a certificate")
	}
	c.Close()

	message := []byte("From: sender@example.org\r\nTo: qa@demo.hooks.example.com\r\nDate: Tue, 29 Dec 2026 12:00:00 +0000\r\nMessage-ID: <msg-1@example.org>\r\nSubject: Hello hooks\r\n\r\nbody line\r\n")
	rcptErrors, dataErr := sendMail(t, addr, "mail.target.example", "", []string{"qa@demo.hooks.example.com"}, message)
	if len(rcptErrors) != 0 || dataErr != nil {
		t.Fatalf("send = %v, %v", rcptErrors, dataErr)
	}

	after := mustList(t, svc.Store(), EventQuery{Lease: "demo"})
	if len(after) != before+1 {
		t.Fatalf("events = %d, want %d", len(after), before+1)
	}
	e := after[0]
	if e.Lease != "demo" || e.Proto != ProtoSMTP || e.Peer == "" || e.SMTP == nil {
		t.Fatalf("event = %+v", e)
	}
	s := e.SMTP
	if s.From != "" || !reflect.DeepEqual(s.Rcpt, []string{"qa@demo.hooks.example.com"}) ||
		s.Helo != "mail.target.example" || s.Size != len(message) || s.Subject != "Hello hooks" ||
		s.Code != 250 || s.TLS {
		t.Fatalf("smtp event = %+v", s)
	}
	wantHeaders := map[string]string{
		"Subject":    "Hello hooks",
		"From":       "sender@example.org",
		"To":         "qa@demo.hooks.example.com",
		"Date":       "Tue, 29 Dec 2026 12:00:00 +0000",
		"Message-ID": "<msg-1@example.org>",
	}
	if len(s.Headers) != len(wantHeaders) {
		t.Fatalf("headers = %+v", s.Headers)
	}
	for name, want := range wantHeaders {
		if got := pairValue(s.Headers, name); got != want {
			t.Errorf("header %s = %q, want %q", name, got, want)
		}
	}
	_, body, err := svc.Store().GetEvent(e.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(body, message) {
		t.Fatalf("stored body = %q, want %q", body, message)
	}
}

func TestSMTPServerRecipients(t *testing.T) {
	svc := testService(t)
	for _, label := range []string{"demo", "other"} {
		if _, err := svc.CreateLease(label); err != nil {
			t.Fatal(err)
		}
	}
	demoBefore := len(mustList(t, svc.Store(), EventQuery{Lease: "demo"}))
	otherBefore := len(mustList(t, svc.Store(), EventQuery{Lease: "other"}))
	addr := startSMTPServer(t, svc, nil)
	message := []byte("Subject: recipients\r\n\r\nbody\r\n")

	rcptErrors, dataErr := sendMail(t, addr, "mail.target.example", "sender@example.org",
		[]string{"QA@Demo.Hooks.Example.com", "second@demo.hooks.example.com"}, message)
	if len(rcptErrors) != 0 || dataErr != nil {
		t.Fatalf("send = %v, %v", rcptErrors, dataErr)
	}
	demo := mustList(t, svc.Store(), EventQuery{Lease: "demo"})
	if len(demo) != demoBefore+1 {
		t.Fatalf("demo events = %d, want %d", len(demo), demoBefore+1)
	}
	wantRcpt := []string{"QA@demo.hooks.example.com", "second@demo.hooks.example.com"}
	if !reflect.DeepEqual(demo[0].SMTP.Rcpt, wantRcpt) {
		t.Fatalf("rcpt = %v, want %v", demo[0].SMTP.Rcpt, wantRcpt)
	}

	c, err := smtp.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Hello("mail.target.example"); err != nil {
		c.Close()
		t.Fatal(err)
	}
	if err := c.Mail("sender@example.org", nil); err != nil {
		c.Close()
		t.Fatal(err)
	}
	if err := c.Rcpt("first@demo.hooks.example.com", nil); err != nil {
		c.Close()
		t.Fatal(err)
	}
	smtpErr := smtpCode(t, c.Rcpt("x@other.hooks.example.com", nil), 550)
	if smtpErr.Message != "recipient is on another lease" {
		c.Close()
		t.Fatalf("other lease message = %q", smtpErr.Message)
	}
	c.Close()

	rcptErrors, dataErr = sendMail(t, addr, "mail.target.example", "sender@example.org",
		[]string{"x@ghost.hooks.example.com", "x@foreign.example.org"}, message)
	if dataErr != nil || len(rcptErrors) != 2 {
		t.Fatalf("rejected send = %v, %v", rcptErrors, dataErr)
	}
	unknown := smtpCode(t, rcptErrors["x@ghost.hooks.example.com"], 550)
	if unknown.Message != "unknown lease" {
		t.Fatalf("unknown lease message = %q", unknown.Message)
	}
	smtpCode(t, rcptErrors["x@foreign.example.org"], 550)

	if got := len(mustList(t, svc.Store(), EventQuery{Lease: "demo"})); got != demoBefore+1 {
		t.Fatalf("demo events after rejects = %d, want %d", got, demoBefore+1)
	}
	if got := len(mustList(t, svc.Store(), EventQuery{Lease: "other"})); got != otherBefore {
		t.Fatalf("other events = %d, want %d", got, otherBefore)
	}
}

func TestSMTPServerOversized(t *testing.T) {
	cfg := testHooksConfig(filepath.Join(t.TempDir(), "hooks.db"))
	cfg.MaxMessageBytes = 1024
	svc := NewService(cfg, zap.NewNop())
	t.Cleanup(func() { svc.Shutdown(context.Background()) })
	if _, err := svc.CreateLease("demo"); err != nil {
		t.Fatal(err)
	}
	before := len(mustList(t, svc.Store(), EventQuery{Lease: "demo"}))
	addr := startSMTPServer(t, svc, nil)

	message := []byte("Subject: big\r\n\r\n")
	for len(message) < 2048 {
		message = append(message, "0123456789abcdef\r\n"...)
	}
	message = message[:2048]
	rcptErrors, dataErr := sendMail(t, addr, "mail.target.example", "sender@example.org",
		[]string{"qa@demo.hooks.example.com"}, message)
	if len(rcptErrors) != 0 {
		t.Fatalf("rcpt errors = %v", rcptErrors)
	}
	smtpErr := smtpCode(t, dataErr, 552)
	if smtpErr.Message != "max message size exceeded" {
		t.Fatalf("oversize message = %q", smtpErr.Message)
	}
	if got := len(mustList(t, svc.Store(), EventQuery{Lease: "demo"})); got != before {
		t.Fatalf("events = %d, want %d", got, before)
	}
}

func TestSMTPServerStoreFailed(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := NewService(testHooksConfig(filepath.Join(blocker, "hooks.db")), zap.NewNop())
	t.Cleanup(func() { svc.Shutdown(context.Background()) })
	if svc.Store() != nil {
		t.Fatal("the store opened")
	}
	addr := startSMTPServer(t, svc, nil)

	rcptErrors, dataErr := sendMail(t, addr, "mail.target.example", "sender@example.org",
		[]string{"qa@demo.hooks.example.com"}, []byte("Subject: lost\r\n\r\nbody\r\n"))
	if dataErr != nil || len(rcptErrors) != 1 {
		t.Fatalf("send = %v, %v", rcptErrors, dataErr)
	}
	smtpCode(t, rcptErrors["qa@demo.hooks.example.com"], 451)
	if svc.Store() != nil {
		t.Fatal("a store appeared")
	}
}

func TestSMTPServerSessionCap(t *testing.T) {
	cfg := testHooksConfig(filepath.Join(t.TempDir(), "hooks.db"))
	cfg.SMTPSessions = 1
	svc := NewService(cfg, zap.NewNop())
	t.Cleanup(func() { svc.Shutdown(context.Background()) })
	addr := startSMTPServer(t, svc, nil)

	first, err := smtp.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Hello("mail.one.example"); err != nil {
		first.Close()
		t.Fatal(err)
	}
	second, err := smtp.Dial(addr)
	if err != nil {
		first.Close()
		t.Fatal(err)
	}
	smtpCode(t, second.Hello("mail.two.example"), 421)
	second.Close()
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(3 * time.Second)
	var lastErr error
	for {
		c, err := smtp.Dial(addr)
		if err != nil {
			t.Fatal(err)
		}
		err = c.Hello("mail.three.example")
		if err == nil {
			c.Close()
			break
		}
		lastErr = err
		c.Close()
		if time.Now().After(deadline) {
			t.Fatalf("session slot not released: %v", lastErr)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSMTPServerReset(t *testing.T) {
	svc := testService(t)
	if _, err := svc.CreateLease("demo"); err != nil {
		t.Fatal(err)
	}
	before := len(mustList(t, svc.Store(), EventQuery{Lease: "demo"}))
	addr := startSMTPServer(t, svc, nil)

	c, err := smtp.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Hello("mail.target.example"); err != nil {
		t.Fatal(err)
	}
	if err := c.Mail("sender@example.org", nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Rcpt("qa@demo.hooks.example.com", nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Reset(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Data(); err == nil {
		t.Fatal("DATA after RSET succeeded")
	} else {
		smtpCode(t, err, 502)
	}

	if err := c.Mail("sender@example.org", nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Rcpt("qa@demo.hooks.example.com", nil); err != nil {
		t.Fatal(err)
	}
	w, err := c.Data()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("Subject: reset\r\n\r\nbody\r\n")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	after := mustList(t, svc.Store(), EventQuery{Lease: "demo"})
	if len(after) != before+1 {
		t.Fatalf("events = %d, want %d", len(after), before+1)
	}
	if after[0].SMTP == nil || after[0].SMTP.Subject != "reset" {
		t.Fatalf("event = %+v", after[0])
	}
}

func TestSMTPServerStartTLSAdvertised(t *testing.T) {
	svc := testService(t)
	certPath, keyPath := testutil.WriteSelfSignedCert(t, t.TempDir(), "mx.hooks.example.com")
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	addr := startSMTPServer(t, svc, &tls.Config{Certificates: []tls.Certificate{cert}})

	c, err := smtp.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Hello("mail.target.example"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := c.Extension("STARTTLS"); !ok {
		t.Fatal("STARTTLS is not advertised")
	}
}

func TestSMTPServerStartTLSStoresTLS(t *testing.T) {
	svc := testService(t)
	if _, err := svc.CreateLease("demo"); err != nil {
		t.Fatal(err)
	}
	before := len(mustList(t, svc.Store(), EventQuery{Lease: "demo"}))
	certPath, keyPath := testutil.WriteSelfSignedCert(t, t.TempDir(), "mx.hooks.example.com")
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	addr := startSMTPServer(t, svc, &tls.Config{Certificates: []tls.Certificate{cert}})

	c, err := smtp.DialStartTLS(addr, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Mail("sender@example.org", nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Rcpt("qa@demo.hooks.example.com", nil); err != nil {
		t.Fatal(err)
	}
	w, err := c.Data()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("Subject: tls\r\n\r\nbody\r\n")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	after := mustList(t, svc.Store(), EventQuery{Lease: "demo"})
	if len(after) != before+1 {
		t.Fatalf("events = %d, want %d", len(after), before+1)
	}
	if after[0].SMTP == nil || !after[0].SMTP.TLS {
		t.Fatalf("smtp event = %+v", after[0].SMTP)
	}
}

func TestSMTPServerNestedMailRejected(t *testing.T) {
	svc := testService(t)
	if _, err := svc.CreateLease("demo"); err != nil {
		t.Fatal(err)
	}
	before := len(mustList(t, svc.Store(), EventQuery{Lease: "demo"}))
	addr := startSMTPServer(t, svc, nil)

	c, err := smtp.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Hello("mail.target.example"); err != nil {
		t.Fatal(err)
	}
	if err := c.Mail("first@example.org", nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Rcpt("qa@demo.hooks.example.com", nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Mail("second@example.org", nil); err != nil {
		t.Fatal(err)
	}
	w, err := c.Data()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("Subject: nested\r\n\r\nbody\r\n")); err != nil {
		t.Fatal(err)
	}
	smtpErr := smtpCode(t, w.Close(), 554)
	if smtpErr.Message != "no valid recipients" {
		t.Fatalf("nested mail message = %q", smtpErr.Message)
	}
	if got := len(mustList(t, svc.Store(), EventQuery{Lease: "demo"})); got != before {
		t.Fatalf("events = %d, want %d", got, before)
	}
}

func TestSMTPServerBDAT(t *testing.T) {
	svc := testService(t)
	if _, err := svc.CreateLease("demo"); err != nil {
		t.Fatal(err)
	}
	addr := startSMTPServer(t, svc, nil)
	message := []byte("Subject: bdat\r\n\r\nchunked body\r\n")

	rcptErrors, dataErr := sendMail(t, addr, "mail.target.example", "", []string{"qa@demo.hooks.example.com"}, message)
	if len(rcptErrors) != 0 || dataErr != nil {
		t.Fatalf("data send = %v, %v", rcptErrors, dataErr)
	}
	events := mustList(t, svc.Store(), EventQuery{Lease: "demo"})
	if len(events) != 1 {
		t.Fatalf("events after DATA = %d, want 1", len(events))
	}
	dataSummary := events[0].SMTP.SMTPSummary
	dataHeaders := events[0].SMTP.Headers

	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	r := bufio.NewReader(conn)
	expectSMTPCode(t, r, 220)
	rawSMTPWrite(t, conn, "EHLO mail.target.example\r\n")
	if text := expectSMTPCode(t, r, 250); !strings.Contains(text, "CHUNKING") {
		t.Fatalf("EHLO extensions = %q", text)
	}
	rawSMTPWrite(t, conn, "MAIL FROM:<>\r\n")
	expectSMTPCode(t, r, 250)
	rawSMTPWrite(t, conn, "RCPT TO:<qa@demo.hooks.example.com>\r\n")
	expectSMTPCode(t, r, 250)

	split := len(message) / 2
	chunk1, chunk2 := message[:split], message[split:]
	rawSMTPWrite(t, conn, "BDAT "+strconv.Itoa(len(chunk1))+"\r\n")
	rawSMTPWrite(t, conn, string(chunk1))
	expectSMTPCode(t, r, 250)
	rawSMTPWrite(t, conn, "BDAT "+strconv.Itoa(len(chunk2))+" LAST\r\n")
	rawSMTPWrite(t, conn, string(chunk2))
	expectSMTPCode(t, r, 250)
	rawSMTPWrite(t, conn, "QUIT\r\n")
	expectSMTPCode(t, r, 221)

	after := mustList(t, svc.Store(), EventQuery{Lease: "demo"})
	if len(after) != 2 {
		t.Fatalf("events after BDAT = %d, want 2", len(after))
	}
	bdat := after[0].SMTP
	if bdat == nil || !reflect.DeepEqual(bdat.SMTPSummary, dataSummary) || !reflect.DeepEqual(bdat.Headers, dataHeaders) {
		t.Fatalf("bdat event = %+v, data summary = %+v", bdat, dataSummary)
	}
	_, body, err := svc.Store().GetEvent(after[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(body, message) {
		t.Fatalf("bdat body = %q, want %q", body, message)
	}
}

func TestSMTPServerDataLineTooLong(t *testing.T) {
	svc := testService(t)
	if _, err := svc.CreateLease("demo"); err != nil {
		t.Fatal(err)
	}
	before := len(mustList(t, svc.Store(), EventQuery{Lease: "demo"}))
	addr := startSMTPServer(t, svc, nil)

	c, err := smtp.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Hello("mail.target.example"); err != nil {
		t.Fatal(err)
	}
	if err := c.Mail("sender@example.org", nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Rcpt("qa@demo.hooks.example.com", nil); err != nil {
		t.Fatal(err)
	}
	w, err := c.Data()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(bytes.Repeat([]byte("x"), 2100)); err != nil {
		t.Fatal(err)
	}
	smtpErr := smtpCode(t, w.Close(), 500)
	if smtpErr.Message != "line too long" {
		t.Fatalf("long line message = %q", smtpErr.Message)
	}
	if got := len(mustList(t, svc.Store(), EventQuery{Lease: "demo"})); got != before {
		t.Fatalf("events = %d, want %d", got, before)
	}
}

func TestSMTPServerDecodesSubject(t *testing.T) {
	svc := testService(t)
	if _, err := svc.CreateLease("demo"); err != nil {
		t.Fatal(err)
	}
	addr := startSMTPServer(t, svc, nil)
	rawSubject := "=?UTF-8?Q?R=C3=A9sum=C3=A9?="
	message := []byte("Subject: " + rawSubject + "\r\n\r\nbody\r\n")
	rcptErrors, dataErr := sendMail(t, addr, "mail.target.example", "sender@example.org", []string{"qa@demo.hooks.example.com"}, message)
	if len(rcptErrors) != 0 || dataErr != nil {
		t.Fatalf("send = %v, %v", rcptErrors, dataErr)
	}
	events := mustList(t, svc.Store(), EventQuery{Lease: "demo"})
	if len(events) != 1 || events[0].SMTP == nil {
		t.Fatalf("events = %+v", events)
	}
	if events[0].SMTP.Subject != "R\xc3\xa9sum\xc3\xa9" {
		t.Fatalf("subject = %q", events[0].SMTP.Subject)
	}
	if got := pairValue(events[0].SMTP.Headers, "Subject"); got != rawSubject {
		t.Fatalf("raw subject header = %q, want %q", got, rawSubject)
	}
}
