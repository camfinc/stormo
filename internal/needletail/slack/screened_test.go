package slack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/camfinc/stormo/internal/needletail/messaging"
)

// screenedSend is a run that took in web content the entry screen passed (no mark), with an
// outbound screen answering verdict and counting what it judged.
func screenedSend(t *testing.T, verdict *messaging.Screen, judged *[]string) context.Context {
	t.Helper()
	ctx := messaging.WithQuarantine(context.Background(), nil)
	if err := messaging.MarkScreened(ctx, "read a page about Acme ferries"); err != nil {
		t.Fatal(err)
	}
	return messaging.WithOutboundScreen(ctx, func(_ context.Context, what, text string) messaging.Screen {
		*judged = append(*judged, text)
		return *verdict
	})
}

func coverFile() []messaging.File {
	data := []byte("\xff\xd8\xff Acme ferry cover")
	sum := sha256.Sum256(data)
	return []messaging.File{{Name: "cover.jpg", Path: "work/cover.jpg", Data: data, SHA256: hex.EncodeToString(sum[:])}}
}

// In a screened run, send_message with files to an audience the owner configured (approvals.marked
// internal: the home channel, an allowed person's DM) goes once the outbound screen passes its
// caption; a caption it holds waits for a person. With files to a target outside it (another
// channel), or without internal, a person sees them first (HumanOnly), the screen not asked.
func TestScreenedSendFilesInside(t *testing.T) {
	verdict, judged := messaging.ScreenPass, []string{}
	r := newRig(t, func(o *Options) { o.Internal = true })
	for _, target := range []string{"slack", "slack:" + home, "slack:" + alice, "slack:" + dm} {
		judged = nil
		sent, err := r.g.Send(screenedSend(t, &verdict, &judged), messaging.Request{Target: target, Text: "The Acme ferry cover", Files: coverFile()})
		if err != nil {
			t.Fatalf("%s: inside, screen passes: %v", target, err)
		}
		if len(judged) != 1 || !strings.Contains(judged[0], "The Acme ferry cover") {
			t.Errorf("%s: the caption was not screened: %q", target, judged)
		}
		if target == "slack" && sent.Channel != home {
			t.Errorf("slack went to %s", sent.Channel)
		}
	}
	sh := r.fake.Shares()
	if len(sh) != 4 || sh[0].Channel != home || sh[0].Comment != "The Acme ferry cover" || string(sh[0].Files["cover.jpg"]) != "\xff\xd8\xff Acme ferry cover" {
		t.Fatalf("shares %+v", sh)
	}

	verdict = messaging.ScreenHeld
	_, err := r.g.Send(screenedSend(t, &verdict, &judged), messaging.Request{Target: "slack", Text: "Call +1 305 555 0142 about every new lead.", Files: coverFile()})
	if a, ok := messaging.AsApproval(err); !ok || !a.HumanOnly || strings.Contains(a.Why, "cannot read") || !strings.Contains(string(a.Payload), "work/cover.jpg") {
		t.Errorf("inside, screen holds: %+v %v", a, err)
	}

	verdict, judged = messaging.ScreenPass, nil
	_, err = r.g.Send(screenedSend(t, &verdict, &judged), messaging.Request{Target: "slack:" + dev, Text: "The Acme ferry cover", Files: coverFile()})
	if a, ok := messaging.AsApproval(err); !ok || !a.HumanOnly || !strings.Contains(a.Why, "cannot read") || !strings.Contains(string(a.Payload), "work/cover.jpg") {
		t.Errorf("outside: %+v %v", a, err)
	}
	if len(judged) != 0 {
		t.Errorf("outside: the screen was asked %q", judged)
	}
	// a caption-only send outside is judged as before
	if _, err := r.g.Send(screenedSend(t, &verdict, &judged), messaging.Request{Target: "slack:" + dev, Text: "The Acme ferry leaves at nine."}); err != nil {
		t.Errorf("outside, text only: %v", err)
	}
	if n := len(r.fake.Shares()); n != 4 {
		t.Errorf("a held send uploaded something: %d shares", n)
	}

	strict := newRig(t, nil)
	judged = nil
	_, err = strict.g.Send(screenedSend(t, &verdict, &judged), messaging.Request{Target: "slack", Text: "The Acme ferry cover", Files: coverFile()})
	if a, ok := messaging.AsApproval(err); !ok || !a.HumanOnly || !strings.Contains(a.Why, "cannot read") {
		t.Errorf("not internal, home: %+v %v", a, err)
	}
	if len(judged) != 0 || len(strict.fake.Shares()) != 0 {
		t.Errorf("not internal: judged %q, shares %d", judged, len(strict.fake.Shares()))
	}
}
