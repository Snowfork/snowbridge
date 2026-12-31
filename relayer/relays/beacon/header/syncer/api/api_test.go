package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

func TestSubscribeFinalizedCheckpoint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.WriteHeader(http.StatusOK)

		// Send a comment
		fmt.Fprintf(w, ": welcome\n\n")
		// Send a different event
		fmt.Fprintf(w, "event: other_event\ndata: {}\n\n")
		// Send finalized checkpoint event
		fmt.Fprintf(w, "event: finalized_checkpoint\ndata: {\"block\":\"0x1111111111111111111111111111111111111111111111111111111111111111\",\"state\":\"0x2222222222222222222222222222222222222222222222222222222222222222\",\"epoch\":\"45\"}\n\n")
	}))
	defer server.Close()

	client := NewBeaconClient([]string{server.URL})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	eventsCh, errCh, err := client.SubscribeFinalizedCheckpoint(ctx)
	if err != nil {
		t.Fatalf("failed to subscribe: %v", err)
	}

	select {
	case event := <-eventsCh:
		if event.Epoch != "45" {
			t.Errorf("expected epoch 45, got %s", event.Epoch)
		}
		if event.Block != "0x1111111111111111111111111111111111111111111111111111111111111111" {
			t.Errorf("unexpected block root: %s", event.Block)
		}
	case err := <-errCh:
		t.Fatalf("received stream error: %v", err)
	case <-ctx.Done():
		t.Fatal("timeout waiting for event")
	}
}

// TestSubscribeFinalizedCheckpoint_MidStreamDisconnect verifies that when the
// stream drops after delivering an event, the reader surfaces a non-nil error
// on errCh so the driver can reconnect.
func TestSubscribeFinalizedCheckpoint_MidStreamDisconnect(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		// Deliver one valid event, flush it to the client, then return so the
		// connection closes mid-stream.
		fmt.Fprintf(w, "event: finalized_checkpoint\ndata: {\"block\":\"0x1111111111111111111111111111111111111111111111111111111111111111\",\"state\":\"0x2222222222222222222222222222222222222222222222222222222222222222\",\"epoch\":\"45\"}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	defer server.Close()

	client := NewBeaconClient([]string{server.URL})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	eventsCh, errCh, err := client.SubscribeFinalizedCheckpoint(ctx)
	if err != nil {
		t.Fatalf("failed to subscribe: %v", err)
	}

	// The disconnect must produce both the delivered event and a subsequent
	// stream error. Loop rather than relying on select ordering.
	var gotEvent, gotErr bool
	for !gotEvent || !gotErr {
		select {
		case event := <-eventsCh:
			if event.Epoch != "45" {
				t.Errorf("expected epoch 45, got %s", event.Epoch)
			}
			gotEvent = true
		case streamErr := <-errCh:
			if streamErr == nil {
				t.Fatal("expected a non-nil stream error on disconnect, got nil")
			}
			gotErr = true
		case <-ctx.Done():
			t.Fatalf("timeout waiting for disconnect (gotEvent=%v gotErr=%v)", gotEvent, gotErr)
		}
	}
}

// TestSubscribeFinalizedCheckpoint_MalformedData verifies that a finalized
// checkpoint frame with invalid JSON is skipped (no event emitted, no panic)
// and that the stream keeps processing subsequent well-formed frames.
func TestSubscribeFinalizedCheckpoint_MalformedData(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		// Malformed finalized_checkpoint frame: invalid JSON in data.
		fmt.Fprintf(w, "event: finalized_checkpoint\ndata: {not-valid-json}\n\n")
		// Followed by a well-formed one.
		fmt.Fprintf(w, "event: finalized_checkpoint\ndata: {\"block\":\"0x3333333333333333333333333333333333333333333333333333333333333333\",\"state\":\"0x4444444444444444444444444444444444444444444444444444444444444444\",\"epoch\":\"99\"}\n\n")
	}))
	defer server.Close()

	client := NewBeaconClient([]string{server.URL})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	eventsCh, errCh, err := client.SubscribeFinalizedCheckpoint(ctx)
	if err != nil {
		t.Fatalf("failed to subscribe: %v", err)
	}

	// The malformed frame must be dropped, so the first (and only) event
	// delivered is the well-formed epoch 99 one.
	select {
	case event := <-eventsCh:
		if event.Epoch != "99" {
			t.Errorf("expected epoch 99 (malformed frame should be skipped), got %s", event.Epoch)
		}
		if event.Block != "0x3333333333333333333333333333333333333333333333333333333333333333" {
			t.Errorf("unexpected block root: %s", event.Block)
		}
	case err := <-errCh:
		t.Fatalf("received stream error before valid event: %v", err)
	case <-ctx.Done():
		t.Fatal("timeout waiting for valid event after malformed frame")
	}
}

func TestArchiveFallbackOn404ForHistoricalHeadersAndBlocks(t *testing.T) {
	wantRoot := common.HexToHash("0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	wantSSZ := []byte{0xde, 0xad, 0xbe, 0xef}

	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer primary.Close()

	var archiveHits atomic.Int32
	var sawSSZAccept atomic.Bool
	archive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		archiveHits.Add(1)
		switch r.URL.Path {
		case "/eth/v1/beacon/headers/12345":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"header":{"message":{"slot":"12345","proposer_index":"7","parent_root":"0x01","state_root":"0x02","body_root":"0x03"}}}}`))
		case "/eth/v1/beacon/blocks/12345/root":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"data":{"root":"%s"}}`, wantRoot.Hex())
		case "/eth/v2/beacon/blocks/" + wantRoot.Hex():
			if r.Header.Get("Accept") == "application/octet-stream" {
				sawSSZAccept.Store(true)
			}
			_, _ = w.Write(wantSSZ)
		default:
			http.NotFound(w, r)
		}
	}))
	defer archive.Close()

	client := NewBeaconClient([]string{primary.URL}).WithArchiveEndpoints([]string{archive.URL + "/"})

	hdr, err := client.GetHeaderBySlot(12345)
	if err != nil {
		t.Fatalf("GetHeaderBySlot: %v", err)
	}
	if hdr.Slot != 12345 || hdr.ProposerIndex != 7 {
		t.Fatalf("unexpected header: %+v", hdr)
	}

	root, err := client.GetBeaconBlockRoot(12345)
	if err != nil {
		t.Fatalf("GetBeaconBlockRoot: %v", err)
	}
	if root != wantRoot {
		t.Fatalf("root=%s, want %s", root.Hex(), wantRoot.Hex())
	}

	raw, err := client.GetBeaconBlockBytes(wantRoot)
	if err != nil {
		t.Fatalf("GetBeaconBlockBytes: %v", err)
	}
	if !bytes.Equal(raw, wantSSZ) || !sawSSZAccept.Load() {
		t.Fatalf("raw=%x sawSSZAccept=%v", raw, sawSSZAccept.Load())
	}

	// Missed slot (404 on both primary and archive) still returns ErrNotFound.
	if _, err := client.GetHeaderBySlot(99999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missed slot, got %v", err)
	}

	// Tip qualifiers and large beacon states must never hit archive endpoints.
	hitsBefore := archiveHits.Load()
	if _, err := client.GetHeaderAtHead(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for head, got %v", err)
	}
	if _, err := client.GetHeader("finalized"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for finalized, got %v", err)
	}
	if _, err := client.GetBeaconState("12345"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for state, got %v", err)
	}
	if archiveHits.Load() != hitsBefore {
		t.Fatalf("archive should not be called for head/finalized/state; hits went from %d to %d", hitsBefore, archiveHits.Load())
	}
}

func TestArchiveFallbackSkipsOnNon404AndKeepsPrimaryOnArchiveError(t *testing.T) {
	var primaryStatus atomic.Int32
	primaryStatus.Store(http.StatusInternalServerError)

	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(int(primaryStatus.Load()))
	}))
	defer primary.Close()

	var archiveHits atomic.Int32
	archive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		archiveHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer archive.Close()

	client := NewBeaconClient([]string{primary.URL}).WithArchiveEndpoints([]string{archive.URL})

	if _, err := client.GetHeaderBySlot(12345); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("expected 500 error, got %v", err)
	}
	if archiveHits.Load() != 0 {
		t.Fatalf("archive should not be queried on primary 500; hits=%d", archiveHits.Load())
	}

	primaryStatus.Store(http.StatusNotFound)
	if _, err := client.GetHeaderBySlot(12345); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound when archive fails with 502, got %v", err)
	}
	if archiveHits.Load() != 1 {
		t.Fatalf("expected 1 archive attempt on primary 404, got %d", archiveHits.Load())
	}
	if client.endpoint() != primary.URL {
		t.Fatalf("primary endpoint changed to %s", client.endpoint())
	}
}
