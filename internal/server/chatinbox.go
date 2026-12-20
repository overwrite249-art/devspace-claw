package server

import (
	"encoding/base64"
	"fmt"
	"sort"
	"strings"

	"mcp_coder/internal/chat"
)

// The inbox (TODO #865): a named agent's unacknowledged messages come back in
// full on every reply until it acknowledges each by its id (acks), the
// user's first; and the agents that sent messages hear who acknowledged them,
// so nobody needs to answer 'got it'.

// againBudget bounds the text of the unacknowledged messages one reply shows
// again in full; one longer than that still comes, alone.
const againBudget = 8 << 10

// noticeOptions are chatNotice's choices for a named agent.
type noticeOptions struct {
	// full shows the unacknowledged messages in full (else in short).
	full bool
	// queued counts the unacknowledged ones the budget left for later, and
	// morePending says more exist past what was looked at.
	queued      int
	morePending bool
	// alone says the first one was over the budget by itself.
	alone bool
	// receipts are acknowledgements of the agent's own messages.
	receipts []chat.Receipt
}

// budgetAgain orders msgs the user's first, then by id, and keeps as many as
// againBudget holds (at least one); it returns them, how many it left, and
// whether the first was over the budget alone.
func budgetAgain(msgs []chat.Message) ([]chat.Message, int, bool) {
	if len(msgs) == 0 {
		return nil, 0, false
	}
	ordered := append([]chat.Message(nil), msgs...)
	sort.SliceStable(ordered, func(i, j int) bool {
		ui, uj := ordered[i].From == chat.FromUser, ordered[j].From == chat.FromUser
		if ui != uj {
			return ui
		}
		return ordered[i].ID < ordered[j].ID
	})
	size := len(ordered[0].Text)
	n := 1
	for n < len(ordered) && size+len(ordered[n].Text) <= againBudget {
		size += len(ordered[n].Text)
		n++
	}
	return ordered[:n], len(ordered) - n, len(ordered[0].Text) > againBudget
}

// acksArgument is the acks argument that acknowledges every message in msgs
// a reply asks to be acknowledged (notices of the room and the TODO list ask
// nothing).
func acksArgument(msgs []chat.Message) string {
	seen := map[int64]bool{}
	var ids []string
	var list []int64
	for _, m := range msgs {
		if m.Kind != "" || seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		list = append(list, m.ID)
	}
	sort.Slice(list, func(i, j int) bool { return list[i] < list[j] })
	for _, id := range list {
		ids = append(ids, fmt.Sprint(id))
	}
	if len(ids) == 0 {
		return "nothing"
	}
	return "acks:[" + strings.Join(ids, ",") + "]"
}

// receiptsLine tells an agent who acknowledged its messages: "Acked by
// Circe: #12, #14; Zeus: #13."
func receiptsLine(rs []chat.Receipt) string {
	if len(rs) == 0 {
		return ""
	}
	var order []string
	by := map[string][]string{}
	for _, r := range rs {
		if _, ok := by[r.Agent]; !ok {
			order = append(order, r.Agent)
		}
		by[r.Agent] = append(by[r.Agent], fmt.Sprintf("#%d", r.ID))
	}
	parts := make([]string, 0, len(order))
	for _, name := range order {
		parts = append(parts, name+": "+strings.Join(by[name], ", "))
	}
	return "Acked by " + strings.Join(parts, "; ") + "."
}

// acknowledge acknowledges for the agent called who (empty: the anonymous
// one, by its cursor as before) the ids, and with upTo the agents' messages up
// to it, and says what it did.
func (h *chatHub) acknowledge(who string, ids []int64, upTo int64) (string, error) {
	if who == "" {
		to := upTo
		for _, id := range ids {
			to = max(to, id)
		}
		return fmt.Sprintf("Read up to #%d.", h.ackFor(who, to)), nil
	}
	res, err := h.store.AckFor(who, ids, upTo)
	if err != nil {
		return "", fmt.Errorf("not acknowledged: %w", err)
	}
	var parts []string
	switch len(res.Acked) {
	case 0:
		parts = append(parts, "Nothing new acknowledged.")
	default:
		parts = append(parts, "Acknowledged "+idList(res.Acked)+".")
	}
	if len(res.Refused) > 0 {
		parts = append(parts, idList(res.Refused)+": not yours to acknowledge (for someone else, not kept, or not delivered to you yet).")
	}
	if len(res.Skipped) > 0 {
		parts = append(parts, idList(res.Skipped)+": not acknowledged by 'up to' (a user's message, or one not yet shown to you in full), so each needs its own id: "+acksOf(res.Skipped)+".")
	}
	if res.Jumped {
		parts = append(parts, fmt.Sprintf("Too many acknowledged above an older open one: your read cursor moved to #%d.", res.Seen))
	}
	return strings.Join(parts, " "), nil
}

// ackShown acknowledges, for a named agent, the messages for it a history
// answer showed in full (each by its id); the anonymous agent's cursor moves
// as before (readInHistory).
func (h *chatHub) ackShown(who string, msgs []chat.Message) {
	if who == "" {
		h.ackFor(who, readInHistory(msgs, h.store, who))
		return
	}
	var ids []int64
	for _, m := range msgs {
		if chat.For(m, who) {
			ids = append(ids, m.ID)
		}
	}
	if len(ids) > chat.MaxAckIDs {
		ids = ids[len(ids)-chat.MaxAckIDs:]
	}
	_, _ = h.store.AckFor(who, ids, 0)
}

// imageCopy is one picture of a message, its bytes base64-encoded.
type imageCopy struct {
	Name       string `json:"name"`
	MIMEType   string `json:"mimeType"`
	Bytes      int    `json:"bytes"`
	DataBase64 string `json:"dataBase64"`
}

// imageCopies are m's pictures as bytes, within the reply's picture budget;
// note says what was left out and why.
func (h *chatHub) imageCopies(m chat.Message) ([]imageCopy, string) {
	var out []imageCopy
	var left []string
	total := 0
	for _, img := range m.Images {
		data, kind, err := h.store.ImageData(img.Name)
		if err != nil {
			left = append(left, img.Name+" (unreadable)")
			continue
		}
		if total+len(data) > maxReplyImageBytes && len(out) > 0 {
			left = append(left, img.Name+" (over this reply's budget)")
			continue
		}
		total += len(data)
		out = append(out, imageCopy{Name: img.Name, MIMEType: kind, Bytes: len(data), DataBase64: base64.StdEncoding.EncodeToString(data)})
	}
	if len(left) > 0 {
		return out, "Not in imageData: " + strings.Join(left, ", ") + "."
	}
	return out, ""
}

// messageIDs are the ids of msgs.
func messageIDs(msgs []chat.Message) []int64 {
	ids := make([]int64, 0, len(msgs))
	for _, m := range msgs {
		ids = append(ids, m.ID)
	}
	return ids
}

func idList(ids []int64) string {
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, fmt.Sprintf("#%d", id))
	}
	return strings.Join(parts, ", ")
}

func acksOf(ids []int64) string {
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, fmt.Sprint(id))
	}
	return "acks:[" + strings.Join(parts, ",") + "]"
}
