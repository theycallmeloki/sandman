package console

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func TestAssetMissingOrOutsideRoot(t *testing.T) {
	h := Handler{Assets: fstest.MapFS{"app.js": {Data: []byte("ok")}}, WriteError: func(w http.ResponseWriter, code int, msg string) { http.Error(w, msg, code) }}
	for _, path := range []string{"missing.js", "../app.js", "/app.js"} {
		w := httptest.NewRecorder()
		if err := h.Asset(w, httptest.NewRequest(http.MethodGet, "/ui/"+path, nil)); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusNotFound || w.Body.String() != "no such asset: "+path+"\n" {
			t.Errorf("%q returned %d %q", path, w.Code, w.Body.String())
		}
	}
}
