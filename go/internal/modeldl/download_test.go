package modeldl

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestDownloadFileRejectsTruncatedBodyAndCleansPartFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("short-truncated-body"))
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "encoder.int8.onnx")
	err := downloadFile(srv.URL+"/encoder.int8.onnx", dest)
	if err == nil {
		t.Fatalf("expected error on truncated download, got nil")
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatalf("expected corrupt dest file not to exist, err=%v", statErr)
	}
	if _, statErr := os.Stat(dest + ".part"); !os.IsNotExist(statErr) {
		t.Fatalf("expected temporary .part file to be cleaned up, err=%v", statErr)
	}
}
