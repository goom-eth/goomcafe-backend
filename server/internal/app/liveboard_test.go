package app

import (
	"bufio"
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"goomcafe.et/server/internal/setup"
)

// The staff pages' Live line through the real server (stage A): from the
// number read before the picture, each change comes as the whole things it
// touched, numbered from its event; and what was missed is the same.
func TestTheLiveBoardsLine(t *testing.T) {
	base, _, _, database := startServerWith(t, nil)
	api := newClient(t, base, database)
	res, err := setup.Run(context.Background(), database, setup.Input{
		CafeName: "Entoto Cafe", Calendar: "ethiopian", VATRateBP: 1500,
		OwnerName: "Almaz Tesfaye", OwnerPhone: "0911234567",
	})
	if err != nil {
		t.Fatal(err)
	}
	owner := api.loginOwner("0911234567", res.Password)
	bole := api.ok(owner, "POST", "/branches", map[string]any{"name": "Bole"}, 201).id()
	hall := api.ok(owner, "POST", "/branches/"+bole+"/areas", map[string]any{"name": "Hall"}, 201).id()
	table := api.ok(owner, "POST", "/branches/"+bole+"/tables", map[string]any{"area_id": hall, "number": 4}, 201).id()
	code := stickerCode(api.ok(owner, "POST", "/tables/"+table+"/sticker", nil, 200))
	live := "/manage/branches/" + bole + "/live"

	var last struct {
		ID int64 `json:"id"`
	}
	api.ok(owner, "GET", live+"/events/last", nil, 200).decode(&last)
	req, _ := http.NewRequest("GET", base+"/api/v1"+live+"/events", nil)
	req.Header.Set("Authorization", "Bearer "+owner.token)
	req.Header.Set("Last-Event-ID", strconv.FormatInt(last.ID, 10))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("the line: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	line := bufio.NewReader(resp.Body)
	next := func() (id int64, kind, data string) {
		t.Helper()
		for {
			text, err := line.ReadString('\n')
			if err != nil {
				t.Fatalf("the line ended: %v", err)
			}
			text = strings.TrimSpace(text)
			switch {
			case strings.HasPrefix(text, "id: "):
				id, _ = strconv.ParseInt(strings.TrimPrefix(text, "id: "), 10, 64)
			case strings.HasPrefix(text, "event: "):
				kind = strings.TrimPrefix(text, "event: ")
			case strings.HasPrefix(text, "data: "):
				return id, kind, strings.TrimPrefix(text, "data: ")
			}
		}
	}

	// A guest calls at table 4: the board's line brings the table, calling.
	guest := api.guestJoin(code)
	api.ok(guest, "POST", "/guest/calls", map[string]any{"kind": "call"}, 200)
	for {
		id, kind, data := next()
		if id <= last.ID {
			t.Fatalf("number %d after %d", id, last.ID)
		}
		if kind == "table" && strings.Contains(data, `"need":"called"`) && strings.Contains(data, table) {
			break
		}
	}

	// The same, asked for after a drop.
	var missed struct {
		Events []struct {
			ID   int64          `json:"id"`
			Kind string         `json:"kind"`
			Data map[string]any `json:"data"`
		} `json:"events"`
	}
	api.ok(owner, "GET", live+"/events/missed?after="+strconv.FormatInt(last.ID, 10), nil, 200).decode(&missed)
	found := false
	for _, e := range missed.Events {
		if e.ID <= last.ID {
			t.Errorf("missed %d, not after %d", e.ID, last.ID)
		}
		if e.Kind == "table" && e.Data["need"] == "called" {
			found = true
		}
	}
	if !found {
		t.Errorf("missed: %+v", missed.Events)
	}
	// A number never given: read everything again.
	api.ok(owner, "GET", live+"/events/missed?after="+strconv.FormatInt(last.ID+1_000_000_000, 10), nil, 409)
}
