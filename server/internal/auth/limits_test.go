package auth_test

import (
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"testing"
	"time"

	"goomcafe.et/server/internal/auth"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/ratelimit"
)

// testProxies is where the tests' Caddy is.
var testProxies = ratelimit.Proxies{netip.MustParsePrefix("192.0.2.200/32")}

// refused checks that a is 429 too_many, asking to wait wait.
func refused(t *testing.T, name string, a answer, wait time.Duration) {
	t.Helper()
	if a.status != http.StatusTooManyRequests || a.errorCode() != apierr.CodeTooMany ||
		a.header.Get("Retry-After") != strconv.Itoa(int(wait/time.Second)) {
		t.Errorf("%s: status %d, Retry-After %q, body %s; want 429 and %v", name, a.status, a.header.Get("Retry-After"), a.body, wait)
	}
}

// GOO-88's "done when", in part: repeated wrong PINs are slowed down.
func TestWrongPINsAreSlowedDown(t *testing.T) {
	w := newWorld(t)
	for i := range 5 {
		if a := w.loginStaff("1042", "0000"); a.errorCode() != auth.CodeWrongPIN {
			t.Fatalf("wrong PIN %d: status %d body %s", i+1, a.status, a.body)
		}
	}
	// Then every try waits, the right PIN too, and the wait doubles.
	refused(t, "the sixth try", w.loginStaff("1042", pin), time.Second)
	w.clock.Advance(time.Second)
	w.loginStaff("1042", "0000")
	refused(t, "after the sixth wrong PIN", w.loginStaff("1042", pin), 2*time.Second)
	w.clock.Advance(2 * time.Second)
	w.loginStaff("1042", "1111")
	refused(t, "after the seventh", w.loginStaff("1042", pin), 4*time.Second)

	// Another login is not slowed down, even its capital letters.
	if a := w.loginStaff("m01", pin); a.status != http.StatusOK {
		t.Errorf("another login: status %d", a.status)
	}

	// The right PIN, once the wait is over, starts again from nothing.
	w.clock.Advance(4 * time.Second)
	if a := w.loginStaff("1042", pin); a.status != http.StatusOK {
		t.Fatalf("the right PIN after the wait: status %d body %s", a.status, a.body)
	}
	if a := w.loginStaff("1042", "0000"); a.errorCode() != auth.CodeWrongPIN {
		t.Errorf("a wrong PIN after a success: status %d, want 400 wrong_pin", a.status)
	}
}

func TestTheOwnersPasswordIsSlowedDownToo(t *testing.T) {
	w := newWorld(t)
	for range 5 {
		w.loginOwner("0911234567", "a guess")
	}
	// The same number written another way is the same login.
	refused(t, "the owner", w.loginOwner("+251 911 234 567", ownerPassword), time.Second)
	// The owner's door and the staff door count apart.
	if a := w.loginStaff("M01", pin); a.status != http.StatusOK {
		t.Errorf("the staff door: status %d", a.status)
	}
}

// One address that tries many logins is slowed down, whichever it tries.
// Behind Caddy, the address is the one Caddy names.
func TestOneAddressIsSlowedDown(t *testing.T) {
	w := newWorld(t)
	w.addr = "196.188.1.5:40000"
	for i := range 20 {
		if a := w.loginStaff(strconv.Itoa(3000+i), pin); a.errorCode() != auth.CodeInvalidCredentials {
			t.Fatalf("try %d: status %d", i+1, a.status)
		}
	}
	refused(t, "the 21st try", w.loginStaff("M01", pin), time.Second)

	// Another address is not.
	w.addr = "196.188.1.6:40000"
	if a := w.loginStaff("M01", pin); a.status != http.StatusOK {
		t.Errorf("another address: status %d", a.status)
	}

	// Through Caddy, the address that counts is the one it names.
	w.addr = "192.0.2.200:50000"
	w.realIP = "196.188.1.5"
	refused(t, "the first address, through Caddy", w.loginStaff("M01", pin), time.Second)
	w.realIP = "196.188.1.7"
	if a := w.loginStaff("M01", pin); a.status != http.StatusOK {
		t.Errorf("a third address, through Caddy: status %d", a.status)
	}
	// Anyone else naming an address is not believed.
	w.addr = "196.188.1.5:40001"
	w.realIP = "196.188.1.8"
	refused(t, "the first address, naming another", w.loginStaff("M01", pin), time.Second)
}

// fireAtOnce sends n logins together and returns their answers.
func fireAtOnce(n int, login func(i int) answer) []answer {
	answers := make([]answer, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			answers[i] = login(i)
		}()
	}
	close(start)
	wg.Wait()
	return answers
}

// Wrong PINs sent at once are no way around the limit: one try of a login
// runs at a time, so each is counted before the next starts. The clock
// stands still, so no more than the free tries are ever checked.
func TestWrongPINsSentAtOnceAreCheckedOneAtATime(t *testing.T) {
	w := newWorld(t)
	answers := fireAtOnce(50, func(int) answer { return w.loginStaff("M01", "0000") })
	checked := 0
	for i, a := range answers {
		switch {
		case a.errorCode() == auth.CodeInvalidCredentials:
			checked++
		case a.status != http.StatusTooManyRequests || a.errorCode() != apierr.CodeTooMany || a.header.Get("Retry-After") == "":
			t.Errorf("try %d: status %d body %s; want 400 invalid_credentials or 429 too_many", i+1, a.status, a.body)
		}
	}
	if checked < 1 || checked > 5 {
		t.Errorf("%d of 50 wrong PINs sent at once were checked; want 1 to 5, the free tries", checked)
	}
	// Each one checked was counted: the free tries left are 5 less them,
	// and then even the right PIN waits.
	for i := checked; i < 5; i++ {
		if a := w.loginStaff("M01", "0000"); a.errorCode() != auth.CodeInvalidCredentials {
			t.Fatalf("free try %d after the burst: status %d body %s", i+1, a.status, a.body)
		}
	}
	refused(t, "the right PIN after them", w.loginStaff("M01", pin), time.Second)
	// Once nothing else runs and the wait is over, the right PIN works.
	w.clock.Advance(time.Hour)
	if a := w.loginStaff("M01", pin); a.status != http.StatusOK {
		t.Errorf("the right PIN, later: status %d body %s", a.status, a.body)
	}
}

// Nor are many codes tried at once from one address: only a few of its
// tries run together, so its count is never far behind.
func TestManyCodesTriedAtOnceFromOneAddressAreCounted(t *testing.T) {
	w := newWorld(t)
	w.addr = "196.188.1.5:40000"
	answers := fireAtOnce(80, func(i int) answer { return w.loginStaff(strconv.Itoa(3000+i), pin) })
	checked := 0
	for i, a := range answers {
		switch {
		case a.errorCode() == auth.CodeInvalidCredentials:
			checked++
		case a.status != http.StatusTooManyRequests:
			t.Errorf("try %d: status %d body %s", i+1, a.status, a.body)
		}
	}
	// 20 are free; at most 3 more were already running when the 20th failed.
	if checked < 1 || checked > 20+3 {
		t.Errorf("%d of 80 codes tried at once were checked; want at most 23", checked)
	}
}
