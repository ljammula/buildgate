package requestdriver

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"buildgate/internal/consolelink"
	"buildgate/internal/notify"
	"buildgate/internal/request"
	"buildgate/internal/run"
	"buildgate/internal/sanitize"
)

// requestNotice is what one notification about a request says.
type requestNotice struct {
	// Ask is the headline: what is asked of the operator.
	Ask string
	// Detail is the sentence under it.
	Detail string
	// Next is the command or URL that acts on it, for a reader with no
	// console (the log, Slack, Discord).
	Next string
}

// maxSubjectTitleRunes caps the request title in a notification's Subject.
const maxSubjectTitleRunes = 120

// requestSubject names r as the console does: its project and its title.
func requestSubject(dataDir string, r *request.Request) string {
	title := []rune(request.Title(dataDir, r.ID))
	if len(title) > maxSubjectTitleRunes {
		title = append(title[:maxSubjectTitleRunes], '…')
	}
	switch {
	case len(title) == 0:
		return r.Project
	case r.Project == "":
		return string(title)
	}
	return r.Project + ": " + string(title)
}

// prepareRequestNotification builds the notification that tells the operator
// r waits on them, appends it to r's notifications.log, and records it on r
// (LastNotifiedAt, LastAsk: what an open console tab raises its own
// notification from). It does not save r and does not dispatch: the caller
// does both, in the order its own step needs (notify.DispatchExternal).
//
// The request's title (the operator's text, or a GitHub issue's) and the
// detail (a halt reason can quote a build's output) are made one line of
// plain text first: they reach a banner, an AppleScript string and a webhook.
//
// The link is r's own page in the console, and for a channel read elsewhere
// the same page at the remote console's address. Neither carries a token.
func prepareRequestNotification(dp Deps, dataDir string, r *request.Request, notice requestNotice, now time.Time) notify.Notification {
	ts := now.UTC().Format(time.RFC3339Nano)
	delivered := true
	n := notify.Notification{
		RequestID:  r.ID,
		Ask:        notice.Ask,
		Subject:    sanitize.Line(requestSubject(dataDir, r)),
		Reason:     sanitize.Line(notice.Detail),
		State:      run.State(r.State),
		SentAt:     ts,
		Delivered:  &delivered,
		Next:       notice.Next,
		Link:       consolelink.RequestURL(dp.ConsoleBaseURL(dataDir), r.ID),
		RemoteLink: consolelink.RequestURL(consolelink.RemoteBaseURL(dataDir), r.ID),
	}
	// request.Dir exists since submit; nothing here depends on that.
	if err := os.MkdirAll(request.Dir(dataDir, r.ID), 0o750); err == nil {
		notifyCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		notifyErr := (notify.LogNotifier{Path: RequestNotificationLogPath(dataDir, r.ID)}).Notify(notifyCtx, n)
		cancel()
		if notifyErr != nil {
			delivered = false
			n.DeliveryError = notifyErr.Error()
		}
	}
	r.LastNotifiedAt = ts
	r.LastAsk = notice.Ask
	return n
}

// reviewNotice is the notice for a request waiting in a review state.
// waited is how long it has waited; zero on the first notification.
func reviewNotice(dataDir string, r *request.Request, waited time.Duration) requestNotice {
	approve := fmt.Sprintf("factoryd approve %s (or `factoryd reject -reason ... %s`)", r.ID, r.ID)
	var notice requestNotice
	switch {
	case r.State == request.StatePlanReview:
		detail := "Read the tickets, then approve or request changes."
		if n := len(r.Tickets); n > 0 {
			detail = fmt.Sprintf("%d ticket(s). %s", n, detail)
		}
		notice = requestNotice{Ask: "Plan ready for your review", Detail: detail, Next: approve}
	case r.State.RunsJob() && r.RouteWait != nil:
		// The next step waits for its model route; the sentence names the
		// route, the cause and the fix (RecordRouteWait).
		notice = requestNotice{
			Ask:    "A request is waiting for its model route",
			Detail: r.RouteWait.On,
			Next:   fmt.Sprintf("fix what it names; the worker checks again on its own (or `factoryd cancel %s`)", r.ID),
		}
	case r.State == request.StateBuilding && r.StackedWait != nil:
		// A stacked ticket waits on the earlier ticket's pull request; the
		// sentence names what is wrong and what to do (stackHold.wait).
		notice = requestNotice{
			Ask:    "A stacked ticket is waiting on the earlier ticket's pull request",
			Detail: r.StackedWait.On,
			Next:   fmt.Sprintf("fix what it names; the worker checks again on its own (or `factoryd cancel %s`)", r.ID),
		}
	case r.State == request.StateResumeReview && r.Resume.Parked():
		// Parked: an earlier ticket needs a repair only a person can make;
		// NextAction names it and the two ways on.
		notice = requestNotice{
			Ask:    "An earlier ticket needs you before the request can continue",
			Detail: r.NextAction(),
			Next:   fmt.Sprintf("factoryd retry %s once it is repaired (or `factoryd cancel %s`)", r.ID, r.ID),
		}
	case r.State == request.StateResumeReview:
		// Nothing to edit or approve: a step was lost, and the ways on are
		// the resume verbs (NextAction names the lost state).
		notice = requestNotice{
			Ask:    "A step was lost: choose how to continue",
			Detail: r.NextAction(),
			Next:   fmt.Sprintf("factoryd retry %s (or `-from scratch`, or `factoryd cancel %s`)", r.ID, r.ID),
		}
	default: // request.StateSpecReview, and any state that ends up here.
		notice = requestNotice{Ask: "Spec ready for your review", Detail: "Read it, then approve or request changes.", Next: approve}
	}
	if n := len(r.ReviewNotes); n > 0 && (r.State == request.StateSpecReview || r.State == request.StatePlanReview) {
		notice.Detail += fmt.Sprintf(" The factory left %d note(s) on it.", n)
	}
	if waited >= time.Minute {
		notice.Detail = fmt.Sprintf("Waiting for you for %s. %s", waited.Round(time.Minute), notice.Detail)
	}
	return notice
}

// terminalNotice is the notice for a request that has just halted or been
// quarantined with reason.
func terminalNotice(r *request.Request, reason string) requestNotice {
	ask := "Halted: needs you"
	if r.State == request.StateQuarantined {
		ask = "Quarantined: needs you"
	}
	return requestNotice{Ask: ask, Detail: reason, Next: fmt.Sprintf("factoryd retry %s", r.ID)}
}

// closedNotice is the notice for a request that ended because ticket's pull
// request was closed without merging. It asks nothing: the request is over.
// Another ticket's pull request still open is named, since only a person
// can merge or close it.
func closedNotice(r *request.Request, ticket *request.Ticket) requestNotice {
	detail := fmt.Sprintf("Ticket %d/%d's pull request %s was closed without merging; the request is closed.", ticket.Index, r.TicketCount, ticket.PRURL)
	if open := r.NextAction(); open != "" {
		detail += " " + strings.ToUpper(open[:1]) + open[1:] + "."
	}
	return requestNotice{Ask: "Pull request closed: request closed", Detail: detail}
}

// notifyClosedRequest saves r, just closed, and tells the operator.
func notifyClosedRequest(dp Deps, dataDir string, r *request.Request, ticket *request.Ticket, now time.Time) error {
	n := prepareRequestNotification(dp, dataDir, r, closedNotice(r, ticket), now)
	if err := r.Save(dataDir); err != nil {
		return err
	}
	notify.DispatchExternal(dataDir, dp.NotifyWebhooks(), n)
	return nil
}

// The two things a ticket's pull request can ask of the operator.
const (
	pullRequestAskReview = "review"
	pullRequestAskMerge  = "merge"
)

// pullRequestDraftGrace is how long a pull request the factory has not
// marked ready may stay not ready to merge before the operator is told.
// Checks still running clear by themselves within it; what outlasts it
// (failing checks, a thread that blocks the ready flip, a denied release
// decision, a head the factory did not build) needs a person.
const pullRequestDraftGrace = 10 * time.Minute

// notifyPullRequestWaiting tells the operator, once, that ticket's pull
// request waits on them:
//
//   - "merge", when its MergeReadiness check passed;
//   - "review", when it is not ready to merge and either the factory marked
//     it ready (what is missing will not come by itself), or it has stayed
//     not ready for pullRequestDraftGrace on this head.
//
// A pull request stacked on one that has not merged waits for that one,
// which has its own notification. For one head it sends at most one of each, and never
// "review" after "merge": a thread the operator opens on a pull request
// they were told to merge is not news to them. It records what it sent, and
// since when the head has not been ready, on ticket and r; the caller saves
// r.
func notifyPullRequestWaiting(dp Deps, dataDir string, r *request.Request, ticket *request.Ticket, now time.Time) {
	mr := ticket.MergeReadiness
	if mr == nil || ticket.PRURL == "" {
		return
	}
	var notice requestNotice
	var ask string
	switch {
	case mr.Ready:
		ticket.PRNotReadySince = ""
		ask = pullRequestAskMerge
		review := "and the last code review of the whole diff is clean"
		if mr.NoReviewByDefault {
			review = "and no AI code review ran: it is off by default for a request with no review gate"
		}
		notice = requestNotice{
			Ask:    "Pull request ready to merge",
			Detail: fmt.Sprintf("%s: checks pass, no review thread is open, %s. The factory never merges.", ticket.PRURL, review),
		}
	case ticket.PRState == "stacked" && !ticketBelowMerged(r, ticket):
		// It waits for the pull request under it, which has its own
		// notification; the grace starts when that one has merged.
		ticket.PRNotReadySince = ""
		return
	case ticket.PRState == "ready" || notReadyFor(ticket, mr.HeadSHA, now) >= pullRequestDraftGrace:
		ask = pullRequestAskReview
		notice = requestNotice{
			Ask:    "Pull request ready for your review",
			Detail: fmt.Sprintf("%s is not ready to merge: %s.", ticket.PRURL, strings.Join(mr.Blockers, "; ")),
		}
		if ticket.PRState != "ready" {
			notice.Ask = "Pull request not ready: needs you"
		}
	default:
		return
	}
	sent := ask + ":" + mr.HeadSHA
	if ticket.NotifiedPR == sent || ticket.NotifiedPR == pullRequestAskMerge+":"+mr.HeadSHA {
		return
	}
	if r.TicketCount > 1 {
		notice.Detail = fmt.Sprintf("Ticket %d/%d. %s", ticket.Index, r.TicketCount, notice.Detail)
	}
	notice.Next = ticket.PRURL
	n := prepareRequestNotification(dp, dataDir, r, notice, now)
	ticket.NotifiedPR = sent
	notify.DispatchExternal(dataDir, dp.NotifyWebhooks(), n)
}

// ticketBelowMerged reports whether the pull request of the ticket before
// ticket has merged: from then on nothing but ticket's own state keeps a
// stacked pull request from being ready.
func ticketBelowMerged(r *request.Request, ticket *request.Ticket) bool {
	for i := range r.Tickets {
		if r.Tickets[i].Index == ticket.Index-1 {
			return r.Tickets[i].PRState == "merged"
		}
	}
	return false
}

// notReadyFor is how long ticket's pull request has been checked not ready
// to merge on head, counting from the first such check: it records that
// check's time on ticket ("<head> <time>") and starts again on a new head.
func notReadyFor(ticket *request.Ticket, head string, now time.Time) time.Duration {
	if recorded, since, ok := strings.Cut(ticket.PRNotReadySince, " "); ok && recorded == head {
		if at, err := time.Parse(time.RFC3339Nano, since); err == nil {
			return now.Sub(at)
		}
	}
	ticket.PRNotReadySince = head + " " + now.UTC().Format(time.RFC3339Nano)
	return 0
}
