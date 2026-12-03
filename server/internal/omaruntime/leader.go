package omaruntime

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/multica-ai/multica/server/internal/util"
)

// A squad leader's Squad Operating Protocol tells it to delegate with a
// mention comment and to record its evaluation through the Multica CLI, and
// only a comment created through the comments API triggers the mentioned
// members. The agent has no CLI here, so it states both in its final message
// and the bridge posts them with the task token (the Qoder bridge's contract).

// leaderNote is the contract appended to a leader's prompt. With the Multica
// tools attached the agent may read through them, but the two writes stay the
// bridge's: a comment posted by the agent as well would delegate twice.
func leaderNote(multicaTools bool) string {
	n := "\nSquad leader on Open Managed Agents: you cannot run `multica` commands, and the bridge performs the delegation comment and the evaluation record from the Squad Operating Protocol for you. Do not change code or open merge requests."
	if multicaTools {
		n += " You may use the Multica tools to read what you need (the issue, its comments, the squad and its members), but do not post the delegation comment and do not record the evaluation with a tool: the bridge does both from your final message, and doing either yourself would delegate twice."
	}
	return n + ` End your turn with a final message in exactly this form:

OUTCOME: action | no_action | failed
REASON: <one short line>
<the comment body to post on the issue, using the exact mention markdown from the Squad Roster; leave it empty for no_action>
`
}

var leaderOutcomeLine = regexp.MustCompile(`(?im)^\s*\**OUTCOME\**\s*:\s*\**\s*(action|no_action|failed)\b.*$`)
var leaderReasonLine = regexp.MustCompile(`(?im)^\s*\**REASON\**\s*:\s*\**\s*(.*)$`)

// parseLeaderOutput reads the contract in leaderNote. Output without an
// OUTCOME line is treated as an action whose whole text is the comment, so a
// leader that ignored the format still delegates.
func parseLeaderOutput(output string) (outcome, reason, comment string) {
	loc := leaderOutcomeLine.FindStringSubmatchIndex(output)
	if loc == nil {
		return "action", "", strings.TrimSpace(output)
	}
	outcome = strings.ToLower(output[loc[2]:loc[3]])
	rest := output[loc[1]:]
	if m := leaderReasonLine.FindStringSubmatchIndex(rest); m != nil && strings.TrimSpace(rest[:m[0]]) == "" {
		reason = strings.TrimSpace(strings.Trim(rest[m[2]:m[3]], "*"))
		rest = rest[m[1]:]
	}
	comment = strings.TrimSpace(rest)
	if outcome == "no_action" {
		comment = ""
	}
	return outcome, reason, comment
}

const (
	leaderRestartedAfterWrite  = "the bridge restarted during squad leader delivery; check the issue comments and activity before retrying, because members may already be running"
	leaderRestartedBeforeWrite = "the bridge restarted before the squad leader turn was delivered; trigger the leader again"
	leaderUncertainComment     = "squad leader comment delivery could not be confirmed; check the issue comments before retrying, because members may already be running"
	leaderUncertainEvaluation  = "squad evaluation delivery could not be confirmed; check the issue activity before retrying and do not repeat the delegation"
)

// deliverLeader posts the delegation comment and records its actual dispatch
// result before the task completes. Only a definite rate-limit refusal permits
// a retry; every other unconfirmed write fails the run without a replay.
func (b *Bridge) deliverLeader(ctx context.Context, r *Run) error {
	l, d := r.Plan.Leader, r.Delivery
	if d.Recorded {
		return nil
	}
	ticket := b.tickets[r.TaskID]
	if ticket == "" {
		// The task token is never journaled, so after a restart there is
		// nothing to write with.
		if d.CommentSubmitted || d.Commented {
			return b.failDelivery(r, leaderRestartedAfterWrite)
		}
		return b.failDelivery(r, leaderRestartedBeforeWrite)
	}
	taskAPI := b.asTask(ticket)
	outcome, reason, comment := parseLeaderOutput(r.Output)
	if outcome == "action" && comment == "" && r.Failure == "" {
		r.Failure = "the squad leader reported action without a delegation comment"
	}
	if d.CommentSubmitted && !d.Commented && r.Failure == "" {
		r.Failure = leaderUncertainComment
	}
	if !d.Commented && comment != "" && r.Failure == "" {
		if err := ctx.Err(); err != nil {
			return err
		}
		body := map[string]any{"content": comment, "type": "comment"}
		if l.TriggerCommentID != "" {
			body["parent_id"] = l.TriggerCommentID
		}
		d.CommentSubmitted = true
		if err := b.sessions.persist(); err != nil {
			return err
		}
		var posted struct {
			TriggerOutcomes []struct {
				TargetType string `json:"target_type"`
				TargetID   string `json:"target_id"`
				Status     string `json:"status"`
				ReasonCode string `json:"reason_code"`
			} `json:"trigger_outcomes"`
		}
		if err := taskAPI.call(ctx, http.MethodPost, "/api/issues/"+url.PathEscape(l.IssueID)+"/comments", body, &posted); err != nil {
			if rateLimited(err) {
				d.CommentSubmitted = false
				if persistErr := b.sessions.persist(); persistErr != nil {
					return persistErr
				}
				return err
			}
			if definitelyRejected(err) {
				r.Failure = "Multica rejected the squad leader comment: " + err.Error()
			} else {
				r.Failure = leaderUncertainComment
			}
		} else {
			d.Commented = true
			// Use labels already visible in the delegation, without looking up
			// names the task may not have permission to read.
			labels := make(map[string]string)
			for _, mention := range util.MentionRe.FindAllStringSubmatch(comment, -1) {
				labels[mention[2]+":"+strings.ToLower(mention[3])] = strings.TrimSpace(mention[1])
			}
			var blocked []string
			for _, target := range posted.TriggerOutcomes {
				if target.Status == "blocked" {
					label := target.TargetID
					if name := labels[target.TargetType+":"+strings.ToLower(target.TargetID)]; name != "" {
						label = fmt.Sprintf("%s [%s]", name, target.TargetID)
					}
					blocked = append(blocked, fmt.Sprintf("%s (%s)", label, target.ReasonCode))
				}
			}
			if len(blocked) > 0 {
				r.Failure = "squad delegation blocked for " + strings.Join(blocked, ", ") + "; other targets may already be running, so do not repeat the delegation"
			}
		}
		if err := b.sessions.persist(); err != nil {
			return err
		}
	}
	if r.Failure != "" {
		outcome, reason = "failed", r.Failure
	}
	if reason == "" {
		reason = fmt.Sprintf("Recorded by the Open Managed Agents bridge (%s)", outcome)
	}
	if d.EvaluationSubmitted {
		return b.failDelivery(r, leaderUncertainEvaluation)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	d.EvaluationSubmitted = true
	if err := b.sessions.persist(); err != nil {
		return err
	}
	err := taskAPI.call(ctx, http.MethodPost, "/api/issues/"+url.PathEscape(l.IssueID)+"/squad-evaluated", map[string]string{"outcome": outcome, "reason": reason}, nil)
	if err != nil {
		if rateLimited(err) {
			d.EvaluationSubmitted = false
			if persistErr := b.sessions.persist(); persistErr != nil {
				return persistErr
			}
			return err
		}
		failure := leaderUncertainEvaluation
		if definitelyRejected(err) {
			failure = "Multica rejected the squad leader evaluation: " + err.Error()
		}
		if r.Failure != "" {
			failure = r.Failure + "; " + failure
		}
		return b.failDelivery(r, failure)
	}
	d.Recorded = true
	if outcome == "failed" {
		r.Failure = reason
	}
	return b.sessions.persist()
}
