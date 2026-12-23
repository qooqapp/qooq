package diskwarn

import (
	"errors"
	"strings"
	"testing"
)

func TestParseSize(t *testing.T) {
	for in, want := range map[string]uint64{
		"":       DefaultThreshold,
		"0":      0,
		"5GiB":   5 << 30,
		"5g":     5 << 30,
		"5GB":    5 << 30,
		"512MiB": 512 << 20,
		"1.5g":   3 << 29,
		"1024":   1024,
	} {
		got, err := ParseSize(in)
		if err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"lots", "-1g", "5x", "5ib", "inf", "NaN", "1e9", "5 gig", "1.2.3g", "g", "99999999999t"} {
		if _, err := ParseSize(bad); err == nil {
			t.Errorf("ParseSize(%q) accepted", bad)
		}
	}
}

func TestLowAndMessage(t *testing.T) {
	if Low(1, 0) {
		t.Error("a threshold of 0 is off")
	}
	if !Low(1<<30, DefaultThreshold) || Low(DefaultThreshold, DefaultThreshold) {
		t.Error("Low compares strictly below the threshold")
	}
	msg := Message("/data", 3<<30, 5<<30)
	for _, w := range []string{"3.0 GiB free on /data", "below 5.0 GiB", "docker system prune", "qooq image rm", EnvVar, "deletes nothing"} {
		if !strings.Contains(msg, w) {
			t.Errorf("message lacks %q: %s", w, msg)
		}
	}
	if strings.Contains(msg, "\n") {
		t.Error("the message is one line")
	}
}

func TestFreeReadsThisMachine(t *testing.T) {
	free, err := Free(t.TempDir())
	if err == ErrUnsupported {
		t.Skip(err)
	}
	if err != nil || free == 0 {
		t.Fatalf("Free = %d, %v", free, err)
	}
}

func TestSpaceAgreesWithFree(t *testing.T) {
	dir := t.TempDir()
	free, total, err := Space(dir)
	if errors.Is(err, ErrUnsupported) {
		t.Skip("not measured on this platform")
	}
	if err != nil {
		t.Fatal(err)
	}
	if total == 0 || free > total {
		t.Fatalf("free=%d total=%d", free, total)
	}
	f, err := Free(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Other writers on the machine move it between the two calls; same order
	// of magnitude is the claim.
	if f > total || f < free/2 {
		t.Errorf("Free=%d, Space free=%d", f, free)
	}
}
