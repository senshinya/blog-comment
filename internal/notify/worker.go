package notify

import (
	"context"
	"log/slog"
	"time"

	"github.com/senshinya/blog-comment/internal/store"
)

var Backoff = []time.Duration{
	time.Minute,
	5 * time.Minute,
	30 * time.Minute,
	2 * time.Hour,
	12 * time.Hour,
}

const MaxAttempts = 5

const maxFinalizeReserve = 5 * time.Second

type Worker struct {
	store  *store.Store
	sender Sender
	log    *slog.Logger
	wake   chan struct{}

	Now          func() time.Time
	PollInterval time.Duration
	BatchSize    int
	BatchTimeout time.Duration
}

func NewWorker(st *store.Store, sender Sender, log *slog.Logger) *Worker {
	return &Worker{
		store:        st,
		sender:       sender,
		log:          log,
		wake:         make(chan struct{}, 1),
		Now:          time.Now,
		PollInterval: 5 * time.Second,
		BatchSize:    10,
		BatchTimeout: 60 * time.Second,
	}
}

func (w *Worker) Wake() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *Worker) RunOnce(ctx context.Context) (int, error) {
	now := w.Now()
	claimed := 0
	err := w.store.Tx(ctx, func(tx *store.Store) error {
		emails, err := tx.ClaimPendingEmails(ctx, now, w.BatchSize)
		if err != nil {
			return err
		}
		claimed = len(emails)
		if claimed == 0 {
			return nil
		}
		commentIDs := make([]int64, 0, claimed)
		seenCommentIDs := make(map[int64]struct{}, claimed)
		for _, email := range emails {
			if email.CommentID == nil {
				continue
			}
			if _, seen := seenCommentIDs[*email.CommentID]; seen {
				continue
			}
			seenCommentIDs[*email.CommentID] = struct{}{}
			commentIDs = append(commentIDs, *email.CommentID)
		}
		comments, err := tx.GetCommentsForShare(ctx, commentIDs)
		if err != nil {
			return err
		}

		messages := make([]Message, 0, claimed)
		live := make([]store.OutboxEmail, 0, claimed)
		cancelled := 0
		for _, email := range emails {
			if email.CommentID != nil {
				comment, exists := comments[*email.CommentID]
				if !exists || comment.Deleted() {
					if err := tx.MarkEmailCancelled(ctx, email.ID); err != nil {
						return err
					}
					cancelled++
					w.log.Info("取消已删除评论的邮件", "outbox_id", email.ID, "kind", email.Kind)
					continue
				}
			}

			messages = append(messages, Message{
				ID:      email.ID,
				To:      email.ToEmail,
				Subject: email.Subject,
				Text:    email.BodyText,
				HTML:    email.BodyHTML,
				Headers: email.Headers,
			})
			live = append(live, email)
		}

		if len(messages) == 0 {
			w.log.Debug("邮件批次处理完成", "claimed", claimed, "sent", 0, "failed", 0, "cancelled", cancelled)
			return nil
		}

		sendCtx, cancelSend := contextForSend(ctx)
		results := w.sender.Send(sendCtx, messages)
		cancelSend()
		sent, failed := 0, 0
		for i, email := range live {
			sendErr := results[i]
			if sendErr == nil {
				if err := tx.MarkEmailSent(ctx, email.ID, now); err != nil {
					return err
				}
				sent++
				continue
			}

			attempts := email.Attempts + 1
			next, dead := NextAttempt(now, attempts)
			if err := tx.MarkEmailFailed(ctx, email.ID, sendErr.Error(), next, dead); err != nil {
				return err
			}
			failed++
			if dead {
				w.log.Error("邮件发送失败，停止重试", "outbox_id", email.ID, "kind", email.Kind, "attempts", attempts)
			} else {
				w.log.Warn("邮件发送失败，等待重试", "outbox_id", email.ID, "kind", email.Kind, "attempts", attempts, "next_attempt_at", next)
			}
		}
		w.log.Debug("邮件批次处理完成", "claimed", claimed, "sent", sent, "failed", failed, "cancelled", cancelled)
		return nil
	})
	return claimed, err
}

func (w *Worker) Run(ctx context.Context) {
	ticker := time.NewTicker(w.PollInterval)
	defer ticker.Stop()

	for {
		for {
			if ctx.Err() != nil {
				return
			}
			n, err := w.runBatch(ctx)
			if err != nil {
				w.log.Warn("邮件批次处理失败")
				break
			}
			if n < w.BatchSize {
				break
			}
		}

		select {
		case <-ctx.Done():
			return
		case <-w.wake:
		case <-ticker.C:
		}
	}
}

func (w *Worker) runBatch(ctx context.Context) (int, error) {
	batchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), w.BatchTimeout)
	defer cancel()
	return w.RunOnce(batchCtx)
}

func contextForSend(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return context.WithCancel(ctx)
	}
	reserve := remaining / 2
	if reserve > maxFinalizeReserve {
		reserve = maxFinalizeReserve
	}
	return context.WithDeadline(ctx, deadline.Add(-reserve))
}

func NextAttempt(now time.Time, attempts int) (time.Time, bool) {
	if attempts >= MaxAttempts {
		return time.Time{}, true
	}
	idx := attempts - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(Backoff) {
		idx = len(Backoff) - 1
	}
	return now.Add(Backoff[idx]), false
}
