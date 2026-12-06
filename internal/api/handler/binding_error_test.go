package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// The panel reads failures from the "error" key. The generated wrappers used
// to send "msg" for a rejected parameter, which nothing on screen showed.
func TestBindingErrorUsesTheErrorKey(t *testing.T) {
	r := gin.New()
	r.GET("/x", func(c *gin.Context) {
		BindingError(c, errors.New("Invalid format for parameter page"), http.StatusBadRequest)
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x?page=abc", nil))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusBadRequest)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if got, _ := body["error"].(string); got != "Invalid format for parameter page" {
		t.Fatalf("error = %q, want the reason", got)
	}
	if _, present := body["msg"]; present {
		t.Fatalf("body still carries the old key: %v", body)
	}
}
