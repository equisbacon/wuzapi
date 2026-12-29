package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"go.mau.fi/whatsmeow/types/events"
)

func TestAccountReachoutTimelockEmitsWebhook(t *testing.T) {
	t.Setenv("WEBHOOK_FORMAT", "json")
	s := makeTestServer(t)

	if !isValidEventType("AccountReachoutTimelock") {
		t.Fatal("AccountReachoutTimelock is not in supportedEventTypes")
	}

	hits := make(chan string, 1)
	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]interface{}
		if err := json.NewDecoder(r.Body).Decode(&payload); err == nil {
			if typ, _ := payload["type"].(string); typ != "" {
				hits <- typ
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer hookSrv.Close()

	const userID, token = "reachout-user", "reachout-token"
	userinfocache.SetDefault(token, Values{m: map[string]string{
		"Id":      userID,
		"Token":   token,
		"Name":    "ReachoutInst",
		"Events":  "All",
		"Webhook": hookSrv.URL,
	}})
	clientManager.SetHTTPClient(userID, resty.New())
	t.Cleanup(func() {
		userinfocache.Delete(token)
		clientManager.DeleteHTTPClient(userID)
	})

	mycli := &MyClient{userID: userID, token: token, db: s.db, s: s}
	mycli.myEventHandler(&events.NotifyAccountReachoutTimelock{EnforcementType: "test", IsActive: true})

	select {
	case typ := <-hits:
		if typ != "AccountReachoutTimelock" {
			t.Fatalf("webhook type = %q", typ)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("webhook not received")
	}
}
