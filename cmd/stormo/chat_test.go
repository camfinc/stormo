package main

import (
	"slices"
	"testing"

	"github.com/camfinc/stormo/pkg/engine"
)

func TestChannels(t *testing.T) {
	list := []engine.Conversation{
		{ID: "swarm-local", Source: "api_server"},
		{ID: "20261209_184039_c196de", Source: "api_server"},
		{ID: "swarm-bus-12", Source: "api_server"},
		{ID: "whatsapp-0a1b2c", Source: "api_server"},
		{ID: "slack-C01-1.2", Source: "slack"},
		{ID: "cron_daily", Source: "cron"},
		{ID: "oneshot-1", Source: "cli"},
		{ID: "legacy"},
	}
	withChannels(list)
	var got []string
	for _, c := range list {
		got = append(got, c.Channel)
	}
	want := []string{"direct", "direct", "swarm", "whatsapp", "slack", "schedule", "cli", "direct"}
	if !slices.Equal(got, want) {
		t.Errorf("channels = %v, want %v", got, want)
	}
	// clear --all clears only the owner's own: never a WhatsApp chat or a swarm thread.
	if ids := directIDs(list); !slices.Equal(ids, []string{"swarm-local", "20261209_184039_c196de", "legacy"}) {
		t.Errorf("directIDs = %v", ids)
	}
}
