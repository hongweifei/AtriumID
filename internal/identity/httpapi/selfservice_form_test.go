package httpapi

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseSelfServiceFormMultipart(t *testing.T) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("current_password", "correct horse battery staple"); err != nil {
		t.Fatalf("write field: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/self-service/password", &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	if err := parseSelfServiceForm(request); err != nil {
		t.Fatalf("parse multipart form: %v", err)
	}
	if got := request.PostFormValue("current_password"); got != "correct horse battery staple" {
		t.Fatalf("current_password = %q", got)
	}
}

func TestParseSelfServiceFormURLEncoded(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/self-service/password", bytes.NewBufferString("current_password=hello"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if err := parseSelfServiceForm(request); err != nil {
		t.Fatalf("parse urlencoded form: %v", err)
	}
	if got := request.PostFormValue("current_password"); got != "hello" {
		t.Fatalf("current_password = %q", got)
	}
}
