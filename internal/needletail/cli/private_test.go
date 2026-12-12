package cli

import "testing"

// Every job's health goes only to a one-to-one conversation: a Slack DM, a Telegram private chat.
func TestPrivateConversation(t *testing.T) {
	for root, want := range map[string]bool{
		"slack-D0000000001-dm":                true,
		"slack-D0000000001-1700000000.000100": true,
		"slack-C0000000009-1700000000.000100": false,
		"slack-G0000000009-dm":                false,
		"swarm-bus-12":                        false,
		"api-x":                               false,
	} {
		if got := privateConversation(root); got != want {
			t.Errorf("%s: %v, want %v", root, got, want)
		}
	}
}
