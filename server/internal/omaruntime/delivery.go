package omaruntime

import (
	"context"
)

// Delivery is how far the bridge got with the writes it owes Multica after a
// turn, journaled so a restart neither repeats a write nor drops one. A write
// is recorded as submitted before it is sent: neither endpoint deduplicates,
// so an unconfirmed one is never replayed.
type Delivery struct {
	// Squad leader.
	CommentSubmitted    bool `json:"comment_submitted,omitempty"`
	Commented           bool `json:"commented,omitempty"`
	EvaluationSubmitted bool `json:"evaluation_submitted,omitempty"`
	Recorded            bool `json:"recorded,omitempty"`
	// Quick-create.
	IssueSubmitted bool `json:"issue_submitted,omitempty"`
	IssueCreated   bool `json:"issue_created,omitempty"`
}

// deliverTurn performs what a completed turn owes Multica before the task is
// completed: a squad leader's comment and evaluation, a quick-create's issue.
// It may turn the run into a failed one; a transient error is returned and
// the next step resumes where this one stopped.
func (b *Bridge) deliverTurn(ctx context.Context, r *Run) error {
	if r.Plan.Leader == nil && r.Plan.QuickCreate == nil {
		return nil
	}
	if r.Delivery == nil {
		r.Delivery = &Delivery{}
	}
	if r.Plan.QuickCreate != nil {
		return b.createQuickIssue(ctx, r)
	}
	return b.deliverLeader(ctx, r)
}

// fail ends the run as failed with reason, keeping what was already written.
func (b *Bridge) failDelivery(r *Run, reason string) error {
	r.Failure = reason
	return b.sessions.persist()
}

// asTask is a Multica client that acts as the task, with the token the bridge
// holds in memory from the claim. It is gone after a restart, which is why
// deliveries that need it record their progress first.
func (b *Bridge) asTask(ticket string) *Client {
	return newClient("Multica", b.multica.base, ticket, b.cfg.WorkspaceID)
}
