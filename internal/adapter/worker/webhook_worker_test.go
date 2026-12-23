package worker

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/recurso-dev/recurso/internal/core/domain"
	"github.com/recurso-dev/recurso/internal/core/port/porttest"
)

type stubDeliveryRepo struct {
	porttest.UnimplementedEventDeliveryRepository
	updated []*domain.EventDelivery
}

func (r *stubDeliveryRepo) Update(_ context.Context, d *domain.EventDelivery) error {
	cp := *d
	r.updated = append(r.updated, &cp)
	return nil
}

type stubEndpointRepo struct {
	porttest.UnimplementedWebhookEndpointRepository
	ep *domain.WebhookEndpoint
}

func (r *stubEndpointRepo) GetByID(_ context.Context, _ uuid.UUID) (*domain.WebhookEndpoint, error) {
	return r.ep, nil
}

type stubEventRepo struct {
	porttest.UnimplementedEventRepository
	ev *domain.Event
}

func (r *stubEventRepo) GetByID(_ context.Context, _ uuid.UUID) (*domain.Event, error) {
	return r.ev, nil
}

func TestWebhookWorker_DeliverSignsAndMarksDelivered(t *testing.T) {
	var gotSig, gotEventID string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSig = r.Header.Get("X-Recurso-Signature")
		gotEventID = r.Header.Get("X-Recurso-Event-ID")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	ev := &domain.Event{ID: uuid.New(), Type: "invoice.paid"}
	ep := &domain.WebhookEndpoint{ID: uuid.New(), URL: srv.URL, Secret: "whsec_test"}
	del := &domain.EventDelivery{ID: uuid.New(), EventID: ev.ID, WebhookEndpointID: ep.ID}

	dRepo := &stubDeliveryRepo{}
	w := NewWebhookWorker(dRepo, &stubEndpointRepo{ep: ep}, &stubEventRepo{ev: ev})
	// Use test server client (default transport blocks loopback via SSRF DialControl).
	w.httpClient = srv.Client()

	w.deliver(context.Background(), del)

	if len(dRepo.updated) != 1 {
		t.Fatalf("expected 1 update, got %d", len(dRepo.updated))
	}
	u := dRepo.updated[0]
	if u.DeliveredAt == nil || u.StatusCode != http.StatusOK {
		t.Fatalf("unexpected delivery state: %+v", u)
	}
	if gotEventID != ev.ID.String() {
		t.Fatalf("event id header = %q, want %q", gotEventID, ev.ID.String())
	}
	mac := hmac.New(sha256.New, []byte(ep.Secret))
	mac.Write(gotBody)
	wantSig := hex.EncodeToString(mac.Sum(nil))
	if gotSig != wantSig {
		t.Fatalf("signature = %q, want %q", gotSig, wantSig)
	}
}

func TestWebhookWorker_RetryBackoffAndTerminalExhaustion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	}))
	defer srv.Close()

	ev := &domain.Event{ID: uuid.New(), Type: "invoice.failed"}
	ep := &domain.WebhookEndpoint{ID: uuid.New(), URL: srv.URL, Secret: "s"}

	t.Run("schedules retry before attempt 5", func(t *testing.T) {
		dRepo := &stubDeliveryRepo{}
		w := NewWebhookWorker(dRepo, &stubEndpointRepo{ep: ep}, &stubEventRepo{ev: ev})
		w.httpClient = srv.Client()
		del := &domain.EventDelivery{ID: uuid.New(), EventID: ev.ID, WebhookEndpointID: ep.ID, Attempt: 1}
		w.deliver(context.Background(), del)
		u := dRepo.updated[0]
		if u.Attempt != 2 || u.DeliveredAt != nil || u.NextRetryAt == nil {
			t.Fatalf("expected scheduled retry, got %+v", u)
		}
		if u.StatusCode != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", u.StatusCode)
		}
	})

	t.Run("marks terminal on attempt 5", func(t *testing.T) {
		dRepo := &stubDeliveryRepo{}
		w := NewWebhookWorker(dRepo, &stubEndpointRepo{ep: ep}, &stubEventRepo{ev: ev})
		w.httpClient = srv.Client()
		del := &domain.EventDelivery{ID: uuid.New(), EventID: ev.ID, WebhookEndpointID: ep.ID, Attempt: 4}
		w.deliver(context.Background(), del)
		u := dRepo.updated[0]
		if u.Attempt != 5 || u.DeliveredAt == nil {
			t.Fatalf("expected terminal delivery at attempt 5, got %+v", u)
		}
	})
}

func TestWebhookWorker_DisableDeliveriesParksStart(t *testing.T) {
	w := NewWebhookWorker(&stubDeliveryRepo{}, &stubEndpointRepo{}, &stubEventRepo{})
	w.DisableDeliveries()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		w.Start(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("Start did not return immediately when deliveries disabled")
	}
}
