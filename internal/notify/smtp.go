package notify

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/senshinya/blog-comment/internal/config"
	mail "github.com/wneessen/go-mail"
)

type SMTPSender struct {
	cfg config.SMTP

	Timeout time.Duration
}

type pendingMessage struct {
	index int
	msg   *mail.Msg
}

func NewSMTPSender(cfg config.SMTP) *SMTPSender {
	return &SMTPSender{cfg: cfg, Timeout: 10 * time.Second}
}

// Check 连接并认证 SMTP，发送 NOOP 后同步关闭连接；它不创建邮件信封或发送正文。
func (s *SMTPSender) Check(ctx context.Context) error {
	client, err := s.client()
	if err != nil {
		return fmt.Errorf("创建 SMTP 客户端: %w", err)
	}
	smtpClient, err := client.DialToSMTPClientWithContext(ctx)
	if err != nil {
		return fmt.Errorf("连接 SMTP: %w", err)
	}
	finishCancel := bindSMTPContext(ctx, smtpClient)

	checkErr := smtpClient.Noop()
	closeErr := client.CloseWithSMTPClient(smtpClient)
	finishCancel()
	if checkErr != nil {
		return fmt.Errorf("检查 SMTP: %w", checkErr)
	}
	if closeErr != nil {
		return fmt.Errorf("关闭 SMTP: %w", closeErr)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("检查 SMTP: %w", err)
	}
	return nil
}

func (s *SMTPSender) Send(ctx context.Context, msgs []Message) []error {
	errs := make([]error, len(msgs))
	pending := make([]pendingMessage, 0, len(msgs))

	for i, msg := range msgs {
		built, err := s.buildMsg(msg)
		if err != nil {
			errs[i] = err
			continue
		}
		pending = append(pending, pendingMessage{index: i, msg: built})
	}
	if len(pending) == 0 {
		return errs
	}

	client, err := s.client()
	if err != nil {
		fillPendingErrors(errs, pending, fmt.Errorf("创建 SMTP 客户端: %w", err))
		return errs
	}
	smtpClient, err := client.DialToSMTPClientWithContext(ctx)
	if err != nil {
		fillPendingErrors(errs, pending, fmt.Errorf("连接 SMTP: %w", err))
		return errs
	}
	finishCancel := bindSMTPContext(ctx, smtpClient)
	defer func() {
		_ = client.CloseWithSMTPClient(smtpClient)
		finishCancel()
	}()

	toSend := make([]*mail.Msg, len(pending))
	for i := range pending {
		toSend[i] = pending[i].msg
	}
	sendErr := client.SendWithSMTPClient(smtpClient, toSend...)
	for _, item := range pending {
		if item.msg.IsDelivered() {
			errs[item.index] = nil
		} else if item.msg.HasSendError() {
			errs[item.index] = item.msg.SendError()
		} else if sendErr != nil {
			errs[item.index] = sendErr
		}
	}

	return errs
}

type smtpDeadlineUpdater interface {
	UpdateDeadline(time.Duration) error
}

// bindSMTPContext keeps cancellation armed until the caller has synchronously closed the
// connection. UpdateDeadline(0) is terminal in the vendored SMTP client, so no later command
// can accidentally make a cancelled connection blocking again.
func bindSMTPContext(ctx context.Context, client smtpDeadlineUpdater) func() {
	cancelApplied := make(chan struct{})
	stopCancel := context.AfterFunc(ctx, func() {
		_ = client.UpdateDeadline(0)
		close(cancelApplied)
	})
	return func() {
		if !stopCancel() {
			<-cancelApplied
		}
	}
}

func (s *SMTPSender) client() (*mail.Client, error) {
	options := []mail.Option{
		mail.WithPort(s.cfg.Port),
		mail.WithTimeout(s.Timeout),
	}
	switch s.cfg.Port {
	case 465:
		options = append(options, mail.WithSSL())
	case 587:
		options = append(options, mail.WithTLSPortPolicy(mail.TLSMandatory))
	default:
		options = append(options, mail.WithTLSPolicy(mail.TLSOpportunistic))
	}
	if s.cfg.Username != "" {
		options = append(options,
			mail.WithSMTPAuth(mail.SMTPAuthAutoDiscover),
			mail.WithUsername(s.cfg.Username),
			mail.WithPassword(s.cfg.Password),
		)
	}
	return mail.NewClient(s.cfg.Host, options...)
}

func (s *SMTPSender) buildMsg(message Message) (*mail.Msg, error) {
	msg := mail.NewMsg()
	if err := msg.From(s.cfg.From); err != nil {
		return nil, fmt.Errorf("发件人 %q: %w", s.cfg.From, err)
	}
	if err := msg.To(message.To); err != nil {
		return nil, fmt.Errorf("收件人: %w", err)
	}
	msg.Subject(message.Subject)
	msg.SetBodyString(mail.TypeTextPlain, message.Text)
	msg.AddAlternativeString(mail.TypeTextHTML, message.HTML)
	for key, value := range message.Headers {
		if strings.EqualFold(key, "Reply-To") {
			if err := msg.ReplyTo(value); err != nil {
				return nil, fmt.Errorf("Reply-To: %w", err)
			}
			continue
		}
		msg.SetGenHeader(mail.Header(key), value)
	}
	return msg, nil
}

func fillPendingErrors(errs []error, pending []pendingMessage, err error) {
	for _, item := range pending {
		errs[item.index] = err
	}
}
