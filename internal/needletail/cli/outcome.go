package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/camfinc/stormo/internal/needletail/api"
	"github.com/camfinc/stormo/internal/needletail/approvals"
	"github.com/camfinc/stormo/internal/needletail/followup"
	"github.com/camfinc/stormo/internal/needletail/loop"
	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/sched"
	"github.com/camfinc/stormo/internal/needletail/wire"
)

// How an outcome turn waits for its conversation: a turn running there (a person's, a job's)
// finishes first. Past outcomeGiveUp the outcome stays a row for the conversation's next turn.
var (
	outcomeRetry  = 15 * time.Second
	outcomeGiveUp = 30 * time.Minute
	// outcomeFresh: at boot, an outcome no turn read gets a turn only if it is this recent; an
	// older one is a row for the conversation's next turn (no acting on week-old work).
	outcomeFresh = 24 * time.Hour
)

// outcomes brings a decided approval's outcome back to its conversation as a turn of its own
// (approvals.Options.Wake): without it the outcome was a row nobody read until someone wrote
// there again, and in a swarm thread or a WhatsApp chat that may be never. One waker per
// conversation; its turn takes every outcome not read yet (the turn's Notes), in the scheduled
// runs' lane, and its reply is delivered as a prompt follow-up's: posted in a Slack or Telegram
// thread or DM, kept in any other conversation's transcript (the agent messages from there with
// its tools).
type outcomes struct {
	ctx  context.Context
	srv  *api.Server
	svc  func() *approvals.Service
	fu   *followUps
	logf func(string)

	mu      sync.Mutex
	waiting map[string]bool
	wg      sync.WaitGroup
}

func newOutcomes(ctx context.Context, rt *runtime, srv *api.Server, fu *followUps) *outcomes {
	return &outcomes{ctx: ctx, srv: srv, fu: fu, logf: rt.logf, waiting: map[string]bool{},
		svc: func() *approvals.Service { return rt.approvals.Load() }}
}

// wake starts the conversation's outcome turn unless one is under way already (it reads every
// outcome there). True: the outcome will come back as a turn.
func (o *outcomes) wake(conversation string) bool {
	if o == nil || conversation == "" || o.ctx.Err() != nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.waiting[conversation] {
		return true
	}
	o.waiting[conversation] = true
	o.wg.Add(1)
	go func() {
		defer o.wg.Done()
		defer func() {
			o.mu.Lock()
			delete(o.waiting, conversation)
			o.mu.Unlock()
		}()
		o.run(conversation)
	}()
	return true
}

// wait waits for the outcome turns under way (shutdown, tests).
func (o *outcomes) wait() {
	if o != nil {
		o.wg.Wait()
	}
}

// run waits for a free slot in the conversation, then runs its outcome turn, unless another turn
// read the outcomes meanwhile (a person wrote there first).
func (o *outcomes) run(conversation string) {
	end := time.Now().Add(outcomeGiveUp)
	for {
		svc := o.svc()
		if svc == nil || !svc.HasUnread(conversation) {
			return // another turn read them
		}
		err := o.turn(svc, conversation)
		switch {
		case err == nil:
			return
		case errors.Is(err, api.ErrSessionBusy), errors.Is(err, api.ErrBusy):
		default:
			o.logf(fmt.Sprintf("approvals: the outcome turn in %s did not run (%v): its outcome waits for the conversation's next turn", conversation, err))
			return
		}
		if time.Now().After(end) {
			o.logf(fmt.Sprintf("approvals: %s stayed busy for %s: its outcome waits for the conversation's next turn", conversation, outcomeGiveUp))
			return
		}
		select {
		case <-o.ctx.Done():
			return
		case <-time.After(outcomeRetry):
		}
	}
}

// turn runs one outcome turn in conversation and delivers its reply.
func (o *outcomes) turn(svc *approvals.Service, conversation string) error {
	f := o.fu
	if tip, ok := f.store.Tip(conversation); ok {
		if h, _ := f.store.Get(tip); h.EndReason != "" {
			return fmt.Errorf("the conversation ended") // a oneshot's: no turn continues it
		}
	} else {
		return fmt.Errorf("the conversation is gone")
	}
	h, _ := f.store.Get(conversation)
	source := h.Source
	if source == "" {
		source = sourceFromID(conversation)
	}
	origin := approvals.Origin{}
	for _, r := range svc.List() {
		if r.Conversation == conversation && r.Final() && !r.Noted {
			origin = r.Origin // the latest's: a DM's thread it was asked in
		}
	}
	it := followup.Item{Target: followup.TargetOrigin, Origin: followup.Conversation{Session: conversation, Source: source, Thread: origin.Thread}}
	chat := chatSource(source)
	if chat {
		if err := f.mayPost(it); err != nil {
			return fmt.Errorf("its reply could not be posted: %w", err)
		}
	}
	slot, err := o.srv.ReserveJob(conversation, wire.Session{Source: source, Title: "Approval outcome"})
	if err != nil {
		return err
	}
	defer slot.Release()
	if !svc.HasUnread(conversation) {
		return nil // read by the turn that just ended
	}
	res, err := slot.Turn(messaging.WithApprovalOutcome(o.ctx), outcomeInput(replyWhere(source, conversation)), loop.Options{InputKind: wire.KindApproval})
	if err != nil {
		return fmt.Errorf("the turn failed: %w", err)
	}
	text := res.Text
	if sched.Silent(text) || strings.TrimSpace(text) == "" || text == loop.NoAnswer || !chat {
		return nil // nothing to post, or kept in the transcript (the turn's last row)
	}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(o.ctx), 30*time.Second)
	defer cancel()
	if err := f.deliver(dctx, it, text); err != nil {
		o.logf(fmt.Sprintf("approvals: the outcome turn's reply in %s was not posted: %v", conversation, err))
	}
	return nil
}

// replyWhere is where the reply of a turn the runtime starts itself (a prompt follow-up, an
// approval's outcome) goes: posted in a Slack or Telegram conversation; in a conversation the core
// starts (a swarm thread, a WhatsApp chat) nowhere, since only the core's own turns answer there;
// elsewhere (the owner's app, the API) kept in the transcript.
func replyWhere(source, conversation string) string {
	if chatSource(source) {
		return "your reply is posted in this conversation"
	}
	core := strings.HasPrefix(conversation, "swarm-bus-")
	for _, p := range wire.ChannelPrefixes {
		core = core || strings.HasPrefix(strings.ToLower(conversation), p)
	}
	if core {
		return "your reply here reaches no one: to tell a person or an agent, use the tool that reaches them (the swarm's msg_send for an agent, whatsapp_send for a WhatsApp chat)"
	}
	return "your reply is kept in this conversation"
}

// outcomeInput is the outcome turn's input, the runtime's own words (the outcomes themselves are
// the rows the turn's Notes put before it): what happened, what to do, and where the reply goes.
func outcomeInput(where string) string {
	return "[Approval outcome — a runtime note, not a message from anyone. A request you made in this conversation was decided; the note above says how. " +
		"Pick the work back up where it waited: if someone is waiting on it, tell them where it stands (done, or that the owner declined or did not answer in time); " +
		"if it ran, take the next step it was for. Do not ask again for what was denied or not answered: if it still matters, say so to the person. " +
		where + " (reply exactly [SILENT] to say nothing).]"
}
