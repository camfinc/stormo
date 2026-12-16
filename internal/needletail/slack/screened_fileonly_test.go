package slack

import (
	"strings"
	"testing"

	"github.com/camfinc/stormo/internal/needletail/messaging"
)

// In a screened run with approvals.marked internal, a file-only send (no caption) to the home
// channel posts without approval: no words for the screen to judge (it is not asked, even one that
// would hold), the file to the audience the owner configured. Outside that audience (another
// channel), or without internal, the same file waits for a person (HumanOnly).
func TestScreenedFileOnlySendInside(t *testing.T) {
	verdict, judged := messaging.ScreenHeld, []string{}
	r := newRig(t, func(o *Options) { o.Internal = true })
	for _, target := range []string{"slack", "slack:" + home} {
		sent, err := r.g.Send(screenedSend(t, &verdict, &judged), messaging.Request{Target: target, Files: coverFile()})
		if err != nil {
			t.Fatalf("%s: a screened file-only send inside: %v", target, err)
		}
		if sent.Channel != home {
			t.Errorf("%s went to %s", target, sent.Channel)
		}
	}
	if len(judged) != 0 {
		t.Errorf("the screen judged a send with no words: %q", judged)
	}
	sh := r.fake.Shares()
	if len(sh) != 2 || sh[0].Channel != home || sh[0].Comment != "" || string(sh[0].Files["cover.jpg"]) != "\xff\xd8\xff Acme ferry cover" {
		t.Fatalf("shares %+v", sh)
	}

	_, err := r.g.Send(screenedSend(t, &verdict, &judged), messaging.Request{Target: "slack:" + dev, Files: coverFile()})
	if a, ok := messaging.AsApproval(err); !ok || !a.HumanOnly || !strings.Contains(a.Why, "cannot read") {
		t.Errorf("outside: %+v %v", a, err)
	}
	strict := newRig(t, nil)
	_, err = strict.g.Send(screenedSend(t, &verdict, &judged), messaging.Request{Target: "slack", Files: coverFile()})
	if a, ok := messaging.AsApproval(err); !ok || !a.HumanOnly || !strings.Contains(a.Why, "cannot read") {
		t.Errorf("not internal: %+v %v", a, err)
	}
	if len(judged) != 0 || len(r.fake.Shares()) != 2 || len(strict.fake.Shares()) != 0 {
		t.Errorf("judged %q, shares %d and %d", judged, len(r.fake.Shares()), len(strict.fake.Shares()))
	}
}
