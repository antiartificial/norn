package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"

	"strings"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	"norn/v2/api/ingress"
	"norn/v2/api/internal/integrationtest"
)

type containedPublicationRecord struct {
	IntentID   string                         `json:"intentId"`
	NodeID     string                         `json:"nodeId"`
	Route      ingress.RenderedRoute          `json:"route"`
	Expected   ingress.PublishedRouteRevision `json:"expected"`
	Generation uint64                         `json:"generation"`
}

func TestContainedPublicationAuthenticatedWorkloadRestartReadback(t *testing.T) {
	client, prefix := integrationtest.Etcd(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	const (
		nodeID       = "ingress-01"
		nodeURI      = "spiffe://norn.test/fleet/ingress-01"
		controlURI   = "spiffe://norn.test/control/route-authority"
		publisherURI = "spiffe://norn.test/control/ingress-publisher"
		observerURI  = "spiffe://norn.test/control/ingress-observer"
		wrongURI     = "spiffe://norn.test/control/unrelated"
	)

	firstRoute := containedWorkloadRoute(t, 90, 10)
	secondRoute := containedWorkloadRoute(t, 0, 100)
	first := containedPublicationRecord{IntentID: "workload-route-step-1", NodeID: nodeID, Route: firstRoute, Generation: 1}
	second := containedPublicationRecord{IntentID: "workload-route-step-2", NodeID: nodeID, Route: secondRoute,
		Expected: ingress.PublishedRouteRevision{Generation: 1, RouteSHA256: firstRoute.SHA256, Present: true}, Generation: 2}
	activeKey := prefix + "/contained-publication/active"
	recordKey := func(intentID string) string { return prefix + "/contained-publication/intents/" + intentID }
	activate := func(record containedPublicationRecord) {
		t.Helper()
		encoded, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		result, err := client.Txn(ctx).Then(
			clientv3.OpPut(recordKey(record.IntentID), string(encoded)),
			clientv3.OpPut(activeKey, record.IntentID),
		).Commit()
		if err != nil || !result.Succeeded {
			t.Fatalf("activate contained publication: response=%+v err=%v", result, err)
		}
	}
	activate(first)

	caPEM, _, ca, caKey := containedCertificate(t, nil, nil, x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "contained publication CA"},
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	})
	controlID, err := url.Parse(controlURI)
	if err != nil {
		t.Fatal(err)
	}
	serverPEM, serverKey, _, _ := containedCertificate(t, ca, caKey, x509.Certificate{
		SerialNumber: big.NewInt(2), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
		URIs: []*url.URL{controlID}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	})
	clientIdentity := func(serial int64, identity string) ([]byte, []byte) {
		t.Helper()
		uri, err := url.Parse(identity)
		if err != nil {
			t.Fatal(err)
		}
		certificate, key, _, _ := containedCertificate(t, ca, caKey, x509.Certificate{
			SerialNumber: big.NewInt(serial), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
			URIs: []*url.URL{uri}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		})
		return certificate, key
	}
	nodePEM, nodeKey := clientIdentity(3, nodeURI)
	publisherPEM, publisherKey := clientIdentity(4, publisherURI)
	observerPEM, observerKey := clientIdentity(5, observerURI)
	wrongPEM, wrongKey := clientIdentity(6, wrongURI)

	routes := t.TempDir()
	traefik := httptest.NewServer(http.NotFoundHandler())
	defer traefik.Close()

	type containedProcess struct {
		authority *httptest.Server
		publisher *httptest.Server
		readback  *httptest.Server
	}
	start := func(etcd *clientv3.Client) containedProcess {
		t.Helper()
		resolve := func(resolveCtx context.Context, intentID, requestedNode string) (*ingress.AuthorizedRoutePublication, error) {
			response, err := etcd.Txn(resolveCtx).Then(clientv3.OpGet(activeKey), clientv3.OpGet(recordKey(intentID))).Commit()
			if err != nil || len(response.Responses) != 2 {
				return nil, fmt.Errorf("read durable publication authority: %w", err)
			}
			active := response.Responses[0].GetResponseRange()
			recordResponse := response.Responses[1].GetResponseRange()
			if len(active.Kvs) != 1 || string(active.Kvs[0].Value) != intentID || len(recordResponse.Kvs) != 1 {
				return nil, fmt.Errorf("publication intent is not active")
			}
			var record containedPublicationRecord
			if json.Unmarshal(recordResponse.Kvs[0].Value, &record) != nil || record.IntentID != intentID || record.NodeID != requestedNode || record.Generation == 0 {
				return nil, fmt.Errorf("publication actor or durable record differs")
			}
			return &ingress.AuthorizedRoutePublication{IntentID: record.IntentID, NodeID: record.NodeID, Route: record.Route,
				Expected: record.Expected, Generation: record.Generation}, nil
		}
		authorityHandler, err := ingress.NewControlRouteAuthorityHandler(map[string]string{nodeURI: nodeID}, resolve)
		if err != nil {
			t.Fatal(err)
		}
		authority := containedTLSServer(t, authorityHandler, caPEM, serverPEM, serverKey)
		remote, err := ingress.NewRemoteRoutePublicationAuthority(authority.URL, controlURI, caPEM, nodePEM, nodeKey)
		if err != nil {
			t.Fatal(err)
		}
		publisherHandler, err := ingress.NewNodePublisherHandler(routes, publisherURI, nodeID, remote)
		if err != nil {
			t.Fatal(err)
		}
		readbackHandler, err := ingress.NewNodeReadbackHandler(routes, traefik.URL, observerURI)
		if err != nil {
			t.Fatal(err)
		}
		return containedProcess{
			authority: authority,
			publisher: containedTLSServer(t, publisherHandler, caPEM, serverPEM, serverKey),
			readback:  containedTLSServer(t, readbackHandler, caPEM, serverPEM, serverKey),
		}
	}
	stop := func(process containedProcess) {
		process.publisher.Close()
		process.readback.Close()
		process.authority.Close()
	}

	process := start(client)
	publisherClient := containedHTTPClient(t, caPEM, publisherPEM, publisherKey)
	wrongPublisher := containedHTTPClient(t, caPEM, wrongPEM, wrongKey)
	wrongRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, process.publisher.URL+"/v1/routes/publish", strings.NewReader(`{"intentId":"`+first.IntentID+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	wrongRequest.Header.Set("Content-Type", "application/json")
	wrongResponse, err := wrongPublisher.Do(wrongRequest)
	if err != nil {
		t.Fatal(err)
	}
	wrongResponse.Body.Close()
	if wrongResponse.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong publisher actor status=%d, want %d", wrongResponse.StatusCode, http.StatusUnauthorized)
	}
	wrongNode, err := ingress.NewRemoteRoutePublicationAuthority(process.authority.URL, controlURI, caPEM, wrongPEM, wrongKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wrongNode(ctx, first.IntentID, nodeID); err == nil {
		t.Fatal("wrong ingress-node identity obtained publication authority")
	}

	publish := func(intentID string, generation uint64, route ingress.RenderedRoute) error {
		t.Helper()
		res, err := publisherClient.Post(process.publisher.URL+"/v1/routes/publish", "application/json", strings.NewReader(`{"intentId":"`+intentID+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			return fmt.Errorf("publisher status %d", res.StatusCode)
		}
		var receipt struct {
			Generation  uint64
			RouteSHA256 string
		}
		if json.NewDecoder(res.Body).Decode(&receipt) != nil || receipt.Generation != generation || receipt.RouteSHA256 != route.SHA256 {
			t.Fatal("receipt differs")
		}
		return nil
	}
	if err := publish(first.IntentID, first.Generation, first.Route); err != nil {
		t.Fatalf("authenticated first workload publication: %v", err)
	}
	if revision := containedReadback(t, ctx, process.readback.URL, caPEM, observerPEM, observerKey, first.Route.RouterName); revision != first.ExpectedAfter() {
		t.Fatalf("independent first readback=%+v", revision)
	}
	wrongReadback := containedHTTPClient(t, caPEM, wrongPEM, wrongKey)
	response, err := wrongReadback.Get(process.readback.URL + "/v1/routes/" + first.Route.RouterName + "/revision")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong readback actor status=%d, want %d", response.StatusCode, http.StatusUnauthorized)
	}

	stop(process)
	restartedClient := integrationtest.EtcdClient(t)
	process = start(restartedClient)
	defer stop(process)
	if err := publish(first.IntentID, first.Generation, first.Route); err != nil {
		t.Fatalf("exact publication replay after handler restart: %v", err)
	}
	if revision := containedReadback(t, ctx, process.readback.URL, caPEM, observerPEM, observerKey, first.Route.RouterName); revision != first.ExpectedAfter() {
		t.Fatalf("restart readback=%+v", revision)
	}

	activate(second)
	if err := publish(second.IntentID, second.Generation, second.Route); err != nil {
		t.Fatalf("successor workload publication: %v", err)
	}
	if err := publish(first.IntentID, first.Generation, first.Route); err == nil {
		t.Fatal("stale workload publication was accepted after successor activation")
	}
	if err := publish(second.IntentID, second.Generation, second.Route); err != nil {
		t.Fatalf("exact successor replay: %v", err)
	}
	if revision := containedReadback(t, ctx, process.readback.URL, caPEM, observerPEM, observerKey, second.Route.RouterName); revision != second.ExpectedAfter() {
		t.Fatalf("successor readback=%+v", revision)
	}
}

func (record containedPublicationRecord) ExpectedAfter() ingress.PublishedRouteRevision {
	return ingress.PublishedRouteRevision{Generation: record.Generation, RouteSHA256: record.Route.SHA256, Present: true}
}

func containedWorkloadRoute(t *testing.T, oldWeight, targetWeight int) ingress.RenderedRoute {
	t.Helper()
	backends := make([]ingress.WeightedBackend, 0, 2)
	if oldWeight > 0 {
		backends = append(backends, ingress.WeightedBackend{DeploymentID: "old-deployment", Weight: oldWeight})
	}
	if targetWeight > 0 {
		backends = append(backends, ingress.WeightedBackend{DeploymentID: "target-deployment", Weight: targetWeight})
	}
	route, err := ingress.RenderWeightedRoute(ingress.WeightedRoute{App: "contained-publication", Process: "web", Region: "local",
		Endpoint: "https://contained-publication.example.test", Backends: backends, PublicPaths: []string{"/proof"},
		RetryGETPaths: []string{"/proof"}, PrivateReadinessPath: "/ready"})
	if err != nil {
		t.Fatal(err)
	}
	return route
}

func containedCertificate(t *testing.T, parent *x509.Certificate, signer *ecdsa.PrivateKey, template x509.Certificate) ([]byte, []byte, *x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if parent == nil {
		parent, signer = &template, key
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, parent, &key.PublicKey, signer)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: private}), certificate, key
}

func containedTLSServer(t *testing.T, handler http.Handler, caPEM, certificatePEM, keyPEM []byte) *httptest.Server {
	t.Helper()
	identity, err := tls.X509KeyPair(certificatePEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		t.Fatal("contained publication CA is invalid")
	}
	server := httptest.NewUnstartedServer(handler)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{identity}, ClientAuth: tls.RequireAndVerifyClientCert,
		ClientCAs: roots, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	return server
}

func containedHTTPClient(t *testing.T, caPEM, certificatePEM, keyPEM []byte) *http.Client {
	t.Helper()
	client, err := ingress.NewMutualTLSNodeClient(caPEM, certificatePEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func containedReadback(t *testing.T, ctx context.Context, origin string, caPEM, certificatePEM, keyPEM []byte, routerName string) ingress.PublishedRouteRevision {
	t.Helper()
	client := containedHTTPClient(t, caPEM, certificatePEM, keyPEM)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/v1/routes/"+routerName+"/revision", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var body struct {
		Generation  uint64 `json:"generation"`
		RouteSHA256 string `json:"routeSHA256"`
		Present     bool   `json:"present"`
	}
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&body) != nil {
		t.Fatalf("readback status=%d", response.StatusCode)
	}
	return ingress.PublishedRouteRevision{Generation: body.Generation, RouteSHA256: body.RouteSHA256, Present: body.Present}
}
