package handler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"norn/v2/api/etcdstore"
)

type catalogIntentFake struct {
	calls int
	err   error
}

func (f *catalogIntentFake) RecordExternalRemovalCatalogIntent(_ context.Context, id, inspector string, intent etcdstore.ExternalRemovalCatalogIntent) (etcdstore.ExternalRemovalCatalogIntentRecord, error) {
	f.calls++
	return etcdstore.ExternalRemovalCatalogIntentRecord{OperationID: id, Intent: intent, ReportedBy: inspector}, f.err
}
func (f *catalogIntentFake) ReadExternalRemovalCatalogIntent(_ context.Context, id string) (etcdstore.ExternalRemovalCatalogIntentRecord, error) {
	f.calls++
	return etcdstore.ExternalRemovalCatalogIntentRecord{OperationID: id}, f.err
}
func TestExternalRemovalCatalogIntentInspectorAndUncertainReadback(t *testing.T) {
	f := &catalogIntentFake{}
	router := chi.NewRouter()
	path := "/operations/{operationID}/catalog"
	router.Post(path, ExternalRemovalCatalogIntent(f))
	router.Get(path, ExternalRemovalCatalogIntent(f))
	id := uuid.NewString()
	p := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, Subject: "fleet-external-removal-inspector:work-staging", TokenID: "inspector", Scopes: []string{ScopeFleetExternalRemovalInspect}, ExpiresAt: time.Now().Add(time.Hour)}
	binding, _ := json.Marshal(map[string]string{"operationId": id})
	sum := sha256.Sum256(binding)
	intent := etcdstore.ExternalRemovalCatalogIntent{OperationID: id, JournalData: []json.RawMessage{}, Database: etcdstore.ExternalRemovalCatalogDatabase{}}
	body, _ := json.Marshal(map[string]interface{}{"bindingSha256": hex.EncodeToString(sum[:]), "intent": intent})
	call := func(method string, principal AccessPrincipal, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/operations/"+id+"/catalog", strings.NewReader(body))
		req = WithAccessPrincipal(req, &principal)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	bad := p
	bad.Scopes = []string{ScopeAdmin}
	if rec := call(http.MethodPost, bad, string(body)); rec.Code != http.StatusForbidden || f.calls != 0 {
		t.Fatalf("unauthorized: %d", rec.Code)
	}
	if rec := call(http.MethodPost, p, strings.Replace(string(body), hex.EncodeToString(sum[:]), strings.Repeat("0", 64), 1)); rec.Code != http.StatusBadRequest || f.calls != 0 {
		t.Fatalf("binding: %d", rec.Code)
	}
	if rec := call(http.MethodPost, p, string(body)); rec.Code != http.StatusCreated || !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	if rec := call(http.MethodGet, p, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"authorizesRelease":false`) {
		t.Fatalf("read: %d %s", rec.Code, rec.Body)
	}
	f.err = errors.New("unknown")
	if rec := call(http.MethodPost, p, string(body)); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "inspect readback") {
		t.Fatalf("uncertain: %d %s", rec.Code, rec.Body)
	}
}
