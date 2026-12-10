package app

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/setup"
)

// The load test of open lines (GOO-99): 300 screens keep a line open
// through the real server while changes keep coming. Every line gets every
// event, in order, none is closed as slow, and an event reaches the
// screens quickly. go test -short leaves it out.
func TestThreeHundredOpenLines(t *testing.T) {
	if testing.Short() {
		t.Skip("the load test opens 300 lines")
	}
	const (
		lines   = 300
		writers = 4
		each    = 25 // events per writer
		total   = writers * each
	)
	base, _, _, database := startServerWith(t, nil)
	ctx := context.Background()
	res, err := setup.Run(ctx, database, setup.Input{
		CafeName: "Entoto Cafe", Calendar: "ethiopian", VATRateBP: 1500,
		OwnerName: "Almaz Tesfaye", OwnerPhone: "0911234567",
	})
	if err != nil {
		t.Fatal(err)
	}
	branch := uuid.New()
	if _, err := database.Exec(ctx, `INSERT INTO branches (id, name) VALUES ($1, 'Bole')`, branch); err != nil {
		t.Fatal(err)
	}
	resp, body := postJSON(t, base+"/api/v1/auth/login/owner", `{"phone":"0911234567","password":"`+res.Password+`"}`)
	var login struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &login); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("login: %d %s", resp.StatusCode, body)
	}

	// Open the lines, each until it is ready.
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: lines}}
	readers := make([]*bufio.Reader, lines)
	for i := range readers {
		req, _ := http.NewRequest("GET", base+"/api/v1/events", nil)
		req.Header.Set("Authorization", "Bearer "+login.Token)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("line %d: %v", i, err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("line %d: %d", i, resp.StatusCode)
		}
		readers[i] = bufio.NewReader(resp.Body)
		for {
			text, err := readers[i].ReadString('\n')
			if err != nil {
				t.Fatalf("line %d closed before it was ready: %v", i, err)
			}
			if strings.HasPrefix(text, "event: ready") {
				break
			}
		}
	}

	// Each line reads its events, noting when each arrived.
	type arrival struct {
		id  int64
		lag time.Duration
	}
	got := make([][]arrival, lines)
	var wg sync.WaitGroup
	for i, r := range readers {
		wg.Go(func() {
			for len(got[i]) < total {
				text, err := r.ReadString('\n')
				if err != nil {
					return // closed: the check below says so
				}
				data, ok := strings.CutPrefix(strings.TrimSpace(text), "data: ")
				if !ok {
					continue
				}
				var e struct {
					ID   int64     `json:"id"`
					Kind string    `json:"kind"`
					At   time.Time `json:"at"`
				}
				if json.Unmarshal([]byte(data), &e) != nil || e.Kind != "order.sent" {
					continue
				}
				got[i] = append(got[i], arrival{e.ID, time.Since(e.At)})
			}
		})
	}

	// Changes keep coming: four writers at once, as four tables ordering.
	log := events.New(nil)
	start := time.Now()
	var writing sync.WaitGroup
	for range writers {
		writing.Go(func() {
			for range each {
				err := database.InTx(ctx, func(tx db.Tx) error {
					return log.Record(ctx, tx, events.Event{Kind: "order.sent", BranchID: branch})
				})
				if err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	writing.Wait()

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("the lines did not get every event in a minute")
	}
	took := time.Since(start)

	var lags []time.Duration
	for i, list := range got {
		if len(list) != total {
			t.Fatalf("line %d got %d of %d events: closed as slow, or lost some", i, len(list), total)
		}
		for j := 1; j < len(list); j++ {
			if list[j].id <= list[j-1].id {
				t.Fatalf("line %d: event %d came after %d", i, list[j].id, list[j-1].id)
			}
		}
		for _, a := range list {
			lags = append(lags, a.lag)
		}
	}
	slices.Sort(lags)
	p50, p99, worst := lags[len(lags)/2], lags[len(lags)*99/100], lags[len(lags)-1]
	t.Logf("%d lines, %d events each, %d deliveries in %v: half within %v, 99%% within %v, the slowest %v",
		lines, total, len(lags), took.Round(time.Millisecond), p50.Round(time.Millisecond), p99.Round(time.Millisecond), worst.Round(time.Millisecond))
	// "Without slowing down": an event reaches nearly every screen within
	// a second, on a test machine shared with the database.
	if p99 > time.Second {
		t.Errorf("99%% of the deliveries took up to %v; want under a second", p99)
	}
}
