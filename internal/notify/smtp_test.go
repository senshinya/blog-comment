package notify_test

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/md5" //nolint:gosec // CRAM-MD5 测试协议要求使用 MD5
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	stdmail "net/mail"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/senshinya/blog-comment/internal/config"
	"github.com/senshinya/blog-comment/internal/notify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	forksmtp "github.com/wneessen/go-mail/smtp"
)

type fakeSMTP struct {
	listener      net.Listener
	reject        string
	username      string
	password      string
	failNoop      bool
	failRset      bool
	failQuit      bool
	stallNoop     bool
	stallQuit     bool
	stallGreeting bool

	mu             sync.Mutex
	conns          int
	open           []net.Conn
	mails          []string
	commands       []string
	quitPeerResult chan error
	handlers       sync.WaitGroup
}

func newFakeSMTP(t *testing.T, reject, username, password string) *fakeSMTP {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	fake := &fakeSMTP{
		listener: listener, reject: reject, username: username, password: password,
		quitPeerResult: make(chan error, 1),
	}
	fake.handlers.Add(1)
	go func() {
		defer fake.handlers.Done()
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				if !errors.Is(acceptErr, net.ErrClosed) {
					t.Errorf("accept SMTP connection: %v", acceptErr)
				}
				return
			}

			fake.mu.Lock()
			fake.conns++
			fake.open = append(fake.open, conn)
			fake.mu.Unlock()

			fake.handlers.Add(1)
			go func() {
				defer fake.handlers.Done()
				fake.handle(t, conn)
			}()
		}
	}()

	t.Cleanup(func() {
		require.NoError(t, listener.Close())
		fake.mu.Lock()
		for _, conn := range fake.open {
			_ = conn.Close()
		}
		fake.mu.Unlock()
		fake.handlers.Wait()
	})

	return fake
}

func (f *fakeSMTP) address(t *testing.T) (string, int) {
	t.Helper()
	host, portText, err := net.SplitHostPort(f.listener.Addr().String())
	require.NoError(t, err)
	port, err := strconv.Atoi(portText)
	require.NoError(t, err)
	return host, port
}

func (f *fakeSMTP) snapshot() (int, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.conns, append([]string(nil), f.mails...)
}

func (f *fakeSMTP) commandSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.commands...)
}

func newPipeSMTPClient(t *testing.T) *forksmtp.Client {
	t.Helper()

	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() {
		_ = clientConn.Close()
		_ = serverConn.Close()
	})
	setupResult := make(chan error, 1)
	go func() {
		reader := bufio.NewReader(serverConn)
		if _, err := io.WriteString(serverConn, "220 pipe SMTP ready\r\n"); err != nil {
			setupResult <- err
			return
		}
		if _, err := reader.ReadString('\n'); err != nil {
			setupResult <- err
			return
		}
		if _, err := io.WriteString(serverConn, "250 pipe SMTP ready\r\n"); err != nil {
			setupResult <- err
			return
		}
		setupResult <- nil
		_, _ = io.Copy(io.Discard, reader)
	}()

	client, err := forksmtp.NewClient(clientConn, "localhost")
	require.NoError(t, err)
	require.NoError(t, client.Hello("localhost"))
	require.NoError(t, <-setupResult)
	return client
}

func requireNoopDeadlineFailure(t *testing.T, client *forksmtp.Client) {
	t.Helper()

	started := time.Now()
	err := client.Noop()
	require.Error(t, err)
	assert.Less(t, time.Since(started), 100*time.Millisecond,
		"terminal deadline 后的 NOOP 不得恢复为阻塞读")
}

func TestSMTPClient_TerminalDeadlineCannotBeExtended(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout time.Duration
	}{
		{name: "zero", timeout: 0},
		{name: "already expired", timeout: -time.Nanosecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newPipeSMTPClient(t)

			require.NoError(t, client.UpdateDeadline(tc.timeout))
			assert.Error(t, client.UpdateDeadline(200*time.Millisecond),
				"terminal deadline 后的正值更新必须被拒绝")
			requireNoopDeadlineFailure(t, client)
		})
	}
}

func TestSMTPClient_TerminalDeadlineOverridesEarlierPositiveUpdate(t *testing.T) {
	client := newPipeSMTPClient(t)

	require.NoError(t, client.UpdateDeadline(200*time.Millisecond))
	require.NoError(t, client.UpdateDeadline(0))
	requireNoopDeadlineFailure(t, client)
}

func (f *fakeSMTP) handle(t *testing.T, conn net.Conn) {
	t.Helper()
	defer conn.Close()

	reader := bufio.NewReader(conn)
	writer := bufio.NewWriter(conn)
	write := func(response string) bool {
		if _, err := writer.WriteString(response); err != nil {
			return false
		}
		return writer.Flush() == nil
	}

	if f.stallGreeting {
		_, _ = reader.ReadByte()
		return
	}
	if !write("220 fake SMTP ready\r\n") {
		return
	}
	authRequired := f.username != "" || f.password != ""
	authenticated := false

	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		command := strings.TrimRight(line, "\r\n")
		upper := strings.ToUpper(command)
		f.mu.Lock()
		f.commands = append(f.commands, upper)
		f.mu.Unlock()

		switch {
		case strings.HasPrefix(upper, "EHLO "), strings.HasPrefix(upper, "HELO "):
			if !write("250-fake\r\n250-AUTH PLAIN CRAM-MD5\r\n250 OK\r\n") {
				return
			}
		case upper == "AUTH CRAM-MD5":
			challenge := []byte("<1234.5678@fake>")
			if !write("334 " + base64.StdEncoding.EncodeToString(challenge) + "\r\n") {
				return
			}
			response, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(response))
			if err != nil {
				if !write("535 invalid CRAM-MD5 response\r\n") {
					return
				}
				continue
			}
			mac := hmac.New(md5.New, []byte(f.password))
			_, _ = mac.Write(challenge)
			expected := fmt.Sprintf("%s %x", f.username, mac.Sum(nil))
			if authRequired && !hmac.Equal(decoded, []byte(expected)) {
				if !write("535 authentication failed\r\n") {
					return
				}
				continue
			}
			authenticated = true
			if !write("235 authenticated\r\n") {
				return
			}
		case strings.HasPrefix(upper, "AUTH "):
			if authRequired {
				if !write("535 authentication failed\r\n") {
					return
				}
				continue
			}
			authenticated = true
			if !write("235 authenticated\r\n") {
				return
			}
		case upper == "*":
			if !write("501 authentication canceled\r\n") {
				return
			}
		case strings.HasPrefix(upper, "MAIL "):
			if authRequired && !authenticated {
				if !write("530 authentication required\r\n") {
					return
				}
				continue
			}
			if !write("250 OK\r\n") {
				return
			}
		case strings.HasPrefix(upper, "RCPT "):
			if f.reject != "" && strings.Contains(command, f.reject) {
				if !write("550 rejected\r\n") {
					return
				}
				continue
			}
			if !write("250 OK\r\n") {
				return
			}
		case upper == "DATA":
			if !write("354 end with <CRLF>.<CRLF>\r\n") {
				return
			}
			var data strings.Builder
			for {
				dataLine, readErr := reader.ReadString('\n')
				if readErr != nil {
					return
				}
				if dataLine == ".\r\n" || dataLine == ".\n" {
					break
				}
				if strings.HasPrefix(dataLine, "..") {
					dataLine = dataLine[1:]
				}
				data.WriteString(dataLine)
			}
			f.mu.Lock()
			f.mails = append(f.mails, data.String())
			f.mu.Unlock()
			if !write("250 queued\r\n") {
				return
			}
		case upper == "QUIT":
			if f.stallQuit {
				_, _ = reader.ReadByte()
				return
			}
			if f.failQuit {
				if !write("421 connection unavailable\r\n") {
					return
				}
				if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
					f.quitPeerResult <- err
					return
				}
				_, err := reader.ReadByte()
				f.quitPeerResult <- err
				return
			}
			_ = write("221 bye\r\n")
			return
		case upper == "NOOP":
			if f.stallNoop {
				_, _ = reader.ReadByte()
				return
			}
			if f.failNoop {
				if !write("421 connection unavailable\r\n") {
					return
				}
				continue
			}
			if !write("250 OK\r\n") {
				return
			}
		case upper == "RSET":
			if f.failRset {
				_ = write("451 reset failed\r\n")
				return
			}
			if !write("250 OK\r\n") {
				return
			}
		default:
			t.Errorf("unexpected SMTP command %q", command)
			if !write("250 OK\r\n") {
				return
			}
		}
	}
}

func TestSMTPSender_SMTPHealthConnectsAuthenticatesWithoutEnvelope(t *testing.T) {
	fake := newFakeSMTP(t, "", "health-user", "health-password")
	host, port := fake.address(t)
	sender := notify.NewSMTPSender(config.SMTP{
		Host: host, Port: port, Username: "health-user", Password: "health-password",
		From: "must-not-be-used@example.com",
	})

	require.NoError(t, sender.Check(context.Background()))
	commands := fake.commandSnapshot()
	assert.Condition(t, func() bool {
		for _, command := range commands {
			if strings.HasPrefix(command, "AUTH ") {
				return true
			}
		}
		return false
	}, "健康检查必须完成 SMTP AUTH")
	assert.Contains(t, commands, "NOOP")
	assert.Contains(t, commands, "QUIT")
	assertSMTPHasNoEnvelope(t, commands)
	_, mails := fake.snapshot()
	assert.Empty(t, mails)
}

func TestSMTPSender_SMTPHealthHonorsContextDuringGreetingNoopAndQuit(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stall func(*fakeSMTP)
	}{
		{name: "greeting", stall: func(fake *fakeSMTP) { fake.stallGreeting = true }},
		{name: "noop", stall: func(fake *fakeSMTP) { fake.stallNoop = true }},
		{name: "quit", stall: func(fake *fakeSMTP) { fake.stallQuit = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeSMTP(t, "", "", "")
			tc.stall(fake)
			host, port := fake.address(t)
			sender := notify.NewSMTPSender(config.SMTP{
				Host: host, Port: port, From: "must-not-be-used@example.com",
			})
			sender.Timeout = 600 * time.Millisecond
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()

			started := time.Now()
			err := sender.Check(ctx)
			require.Error(t, err)
			assert.Less(t, time.Since(started), 500*time.Millisecond)
			assertSMTPHasNoEnvelope(t, fake.commandSnapshot())
			_, mails := fake.snapshot()
			assert.Empty(t, mails)
		})
	}
}

func TestSMTPSender_SMTPHealthReportsAuthenticationAndNoopFailuresWithoutSending(t *testing.T) {
	for _, tc := range []struct {
		name      string
		username  string
		password  string
		configure func(*fakeSMTP, *config.SMTP)
	}{
		{
			name: "authentication", username: "expected", password: "password",
			configure: func(_ *fakeSMTP, cfg *config.SMTP) {
				cfg.Username, cfg.Password = "wrong", "credentials"
			},
		},
		{
			name: "noop",
			configure: func(fake *fakeSMTP, _ *config.SMTP) {
				fake.failNoop = true
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeSMTP(t, "", tc.username, tc.password)
			host, port := fake.address(t)
			cfg := config.SMTP{Host: host, Port: port, From: "must-not-be-used@example.com"}
			tc.configure(fake, &cfg)
			sender := notify.NewSMTPSender(cfg)

			require.Error(t, sender.Check(context.Background()))
			assertSMTPHasNoEnvelope(t, fake.commandSnapshot())
			_, mails := fake.snapshot()
			assert.Empty(t, mails)
		})
	}
}

func assertSMTPHasNoEnvelope(t *testing.T, commands []string) {
	t.Helper()
	for _, command := range commands {
		assert.False(t,
			strings.HasPrefix(command, "MAIL ") || strings.HasPrefix(command, "RCPT ") || command == "DATA",
			"健康检查不得产生邮件信封或正文命令: %q", command,
		)
	}
}

func TestSMTPSender_SendsBatchOverOneConnection(t *testing.T) {
	fake := newFakeSMTP(t, "", "u", "p")
	host, port := fake.address(t)
	sender := notify.NewSMTPSender(config.SMTP{
		Host: host, Port: port, Username: "u", Password: "p",
		From: "信也のブログ <noreply@example.com>",
	})
	assert.Equal(t, 10*time.Second, sender.Timeout)
	sender.Timeout = 5 * time.Second

	errs := sender.Send(context.Background(), []notify.Message{
		{
			To: "a@example.com", Subject: "第一封", Text: "t1", HTML: "<p>h1</p>",
			Headers: map[string]string{"Reply-To": "alice@example.com"},
		},
		{
			To: "b@example.com", Subject: "second", Text: "t2", HTML: "<p>h2</p>",
			Headers: map[string]string{
				"List-Unsubscribe":      "<https://comment.example.com/unsubscribe?token=x>",
				"List-Unsubscribe-Post": "List-Unsubscribe=One-Click",
			},
		},
	})

	require.Len(t, errs, 2)
	assert.NoError(t, errs[0])
	assert.NoError(t, errs[1])
	connections, mails := fake.snapshot()
	assert.Equal(t, 1, connections)
	require.Len(t, mails, 2)

	first, err := stdmail.ReadMessage(strings.NewReader(mails[0]))
	require.NoError(t, err)
	decodedSubject, err := new(mime.WordDecoder).DecodeHeader(first.Header.Get("Subject"))
	require.NoError(t, err)
	assert.Equal(t, "第一封", decodedSubject)
	assert.Equal(t, "<alice@example.com>", first.Header.Get("Reply-To"))
	assert.Contains(t, first.Header.Get("Content-Type"), "multipart/alternative")
	assert.Contains(t, mails[0], "t1")
	assert.Contains(t, mails[0], "<p>h1</p>")

	second, err := stdmail.ReadMessage(strings.NewReader(mails[1]))
	require.NoError(t, err)
	assert.Equal(t, "second", second.Header.Get("Subject"))
	assert.Equal(t, "<https://comment.example.com/unsubscribe?token=x>", second.Header.Get("List-Unsubscribe"))
	assert.Equal(t, "List-Unsubscribe=One-Click", second.Header.Get("List-Unsubscribe-Post"))
	assert.Empty(t, second.Header.Get("Reply-To"))
	assert.Contains(t, mails[1], "t2")
	assert.Contains(t, mails[1], "<p>h2</p>")
}

func TestSMTPSender_SendsWithoutCredentials(t *testing.T) {
	fake := newFakeSMTP(t, "", "", "")
	host, port := fake.address(t)
	sender := notify.NewSMTPSender(config.SMTP{
		Host: host, Port: port, From: "noreply@example.com",
	})

	errs := sender.Send(context.Background(), []notify.Message{
		{To: "a@example.com", Subject: "no auth", Text: "plain", HTML: "<p>html</p>"},
	})

	require.Len(t, errs, 1)
	assert.NoError(t, errs[0])
	connections, mails := fake.snapshot()
	assert.Equal(t, 1, connections)
	require.Len(t, mails, 1)
}

func TestSMTPSender_PerMessageFailure(t *testing.T) {
	fake := newFakeSMTP(t, "bad@example.com", "u", "p")
	host, port := fake.address(t)
	sender := notify.NewSMTPSender(config.SMTP{
		Host: host, Port: port, Username: "u", Password: "p", From: "noreply@example.com",
	})
	sender.Timeout = 5 * time.Second

	errs := sender.Send(context.Background(), []notify.Message{
		{To: "bad@example.com", Subject: "bad", Text: "bad", HTML: "<p>bad</p>"},
		{To: "good@example.com", Subject: "good", Text: "good", HTML: "<p>good</p>"},
	})

	require.Len(t, errs, 2)
	assert.Error(t, errs[0])
	assert.NoError(t, errs[1])
	connections, mails := fake.snapshot()
	assert.Equal(t, 1, connections)
	require.Len(t, mails, 1)
	assert.Contains(t, mails[0], "good@example.com")
}

func TestSMTPSender_SendConnectionFailureFailsAllUndelivered(t *testing.T) {
	fake := newFakeSMTP(t, "", "", "")
	fake.failNoop = true
	host, port := fake.address(t)
	sender := notify.NewSMTPSender(config.SMTP{
		Host: host, Port: port, From: "noreply@example.com",
	})

	errs := sender.Send(context.Background(), []notify.Message{
		{To: "a@example.com", Subject: "a", Text: "a", HTML: "<p>a</p>"},
		{To: "b@example.com", Subject: "b", Text: "b", HTML: "<p>b</p>"},
	})

	require.Len(t, errs, 2)
	assert.Error(t, errs[0])
	assert.Error(t, errs[1])
	_, mails := fake.snapshot()
	assert.Empty(t, mails)
}

func TestSMTPSender_SendHonorsContextDeadlineDuringStalledIO(t *testing.T) {
	fake := newFakeSMTP(t, "", "", "")
	fake.stallNoop = true
	host, port := fake.address(t)
	sender := notify.NewSMTPSender(config.SMTP{
		Host: host, Port: port, From: "noreply@example.com",
	})
	sender.Timeout = 600 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	started := time.Now()
	errs := sender.Send(ctx, []notify.Message{
		{To: "a@example.com", Subject: "stalled", Text: "plain", HTML: "<p>html</p>"},
	})
	elapsed := time.Since(started)

	require.Len(t, errs, 1)
	assert.Error(t, errs[0])
	assert.Less(t, elapsed, 350*time.Millisecond, "Send 不得越过调用者 context deadline")
}

func TestSMTPSender_DialHonorsContextDeadlineDuringStalledGreeting(t *testing.T) {
	fake := newFakeSMTP(t, "", "", "")
	fake.stallGreeting = true
	host, port := fake.address(t)
	sender := notify.NewSMTPSender(config.SMTP{
		Host: host, Port: port, From: "noreply@example.com",
	})
	sender.Timeout = 600 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	started := time.Now()
	errs := sender.Send(ctx, []notify.Message{
		{To: "a@example.com", Subject: "stalled dial", Text: "plain", HTML: "<p>html</p>"},
	})
	elapsed := time.Since(started)

	require.Len(t, errs, 1)
	assert.Error(t, errs[0])
	assert.Less(t, elapsed, 350*time.Millisecond, "SMTP 握手不得越过调用者 context deadline")
}

func TestSMTPSender_RsetFailureAfterDeliveryIsSuccess(t *testing.T) {
	fake := newFakeSMTP(t, "", "", "")
	fake.failRset = true
	host, port := fake.address(t)
	sender := notify.NewSMTPSender(config.SMTP{
		Host: host, Port: port, From: "noreply@example.com",
	})

	errs := sender.Send(context.Background(), []notify.Message{
		{To: "a@example.com", Subject: "a", Text: "a", HTML: "<p>a</p>"},
	})

	require.Len(t, errs, 1)
	assert.NoError(t, errs[0])
	_, mails := fake.snapshot()
	require.Len(t, mails, 1)
}

func TestSMTPSender_ClosesConnectionWhenQuitFails(t *testing.T) {
	fake := newFakeSMTP(t, "", "", "")
	fake.failQuit = true
	host, port := fake.address(t)
	sender := notify.NewSMTPSender(config.SMTP{
		Host: host, Port: port, From: "noreply@example.com",
	})

	errs := sender.Send(context.Background(), []notify.Message{
		{To: "a@example.com", Subject: "a", Text: "a", HTML: "<p>a</p>"},
	})

	require.Len(t, errs, 1)
	assert.NoError(t, errs[0])
	_, mails := fake.snapshot()
	require.Len(t, mails, 1)
	select {
	case peerErr := <-fake.quitPeerResult:
		assert.ErrorIs(t, peerErr, io.EOF, "QUIT 失败后必须强制关闭 socket")
	case <-time.After(2 * time.Second):
		t.Fatal("SMTP peer did not observe connection closure")
	}
}

func TestSMTPSender_SendHonorsContextDeadlineDuringStalledQuit(t *testing.T) {
	fake := newFakeSMTP(t, "", "", "")
	fake.stallQuit = true
	host, port := fake.address(t)
	sender := notify.NewSMTPSender(config.SMTP{
		Host: host, Port: port, From: "noreply@example.com",
	})
	sender.Timeout = 600 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	started := time.Now()
	errs := sender.Send(ctx, []notify.Message{
		{To: "a@example.com", Subject: "delivered", Text: "plain", HTML: "<p>html</p>"},
	})
	elapsed := time.Since(started)

	require.Len(t, errs, 1)
	assert.NoError(t, errs[0], "DATA 已被接受，QUIT 超时不得触发重试")
	_, mails := fake.snapshot()
	require.Len(t, mails, 1)
	assert.Less(t, elapsed, 350*time.Millisecond, "完整 SMTP 会话不得越过调用者 context deadline")
}

func TestSMTPSender_ConnectFailureFailsAll(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	host, portText, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	port, err := strconv.Atoi(portText)
	require.NoError(t, err)
	require.NoError(t, listener.Close())

	sender := notify.NewSMTPSender(config.SMTP{Host: host, Port: port, From: "noreply@example.com"})
	sender.Timeout = time.Second
	errs := sender.Send(context.Background(), []notify.Message{
		{To: "a@example.com", Subject: "a", Text: "a", HTML: "<p>a</p>"},
		{To: "b@example.com", Subject: "b", Text: "b", HTML: "<p>b</p>"},
	})

	require.Len(t, errs, 2)
	assert.Error(t, errs[0])
	assert.Error(t, errs[1])
	assert.Contains(t, errs[0].Error(), "连接 SMTP")
}

func TestSMTPSender_ClosesConnectionWhenAuthenticationSetupFails(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })

	peerResult := make(chan error, 1)
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			peerResult <- acceptErr
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		writer := bufio.NewWriter(conn)
		if _, writeErr := writer.WriteString("220 fake SMTP ready\r\n"); writeErr != nil {
			peerResult <- writeErr
			return
		}
		if flushErr := writer.Flush(); flushErr != nil {
			peerResult <- flushErr
			return
		}
		if _, readErr := reader.ReadString('\n'); readErr != nil {
			peerResult <- readErr
			return
		}
		if _, writeErr := writer.WriteString("250-fake\r\n250-AUTH PLAIN\r\n250 OK\r\n"); writeErr != nil {
			peerResult <- writeErr
			return
		}
		if flushErr := writer.Flush(); flushErr != nil {
			peerResult <- flushErr
			return
		}
		if deadlineErr := conn.SetReadDeadline(time.Now().Add(time.Second)); deadlineErr != nil {
			peerResult <- deadlineErr
			return
		}
		_, readErr := reader.ReadByte()
		peerResult <- readErr
	}()

	host, portText, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	port, err := strconv.Atoi(portText)
	require.NoError(t, err)
	sender := notify.NewSMTPSender(config.SMTP{
		Host: host, Port: port, Username: "u", Password: "p", From: "noreply@example.com",
	})
	errs := sender.Send(context.Background(), []notify.Message{{
		To: "a@example.com", Subject: "x", Text: "x", HTML: "<p>x</p>",
	}})
	require.Len(t, errs, 1)
	assert.Error(t, errs[0])
	assert.Contains(t, errs[0].Error(), "连接 SMTP")

	select {
	case peerErr := <-peerResult:
		assert.ErrorIs(t, peerErr, io.EOF, "失败握手返回后必须立即关闭 socket")
	case <-time.After(2 * time.Second):
		t.Fatal("SMTP peer did not observe connection closure")
	}
}

func TestMemorySender(t *testing.T) {
	memory := &notify.MemorySender{FailTo: map[string]error{"bad@x.com": assert.AnError}}
	errs := memory.Send(context.Background(), []notify.Message{
		{To: "ok@x.com", Subject: "ok"},
		{To: "bad@x.com", Subject: "bad"},
	})

	require.Len(t, errs, 2)
	assert.NoError(t, errs[0])
	assert.ErrorIs(t, errs[1], assert.AnError)
	assert.Equal(t, 1, memory.Count())
	require.Len(t, memory.Sent, 1)
	assert.Equal(t, "ok@x.com", memory.Sent[0].To)

	memory.FailAll = fmt.Errorf("all failed")
	errs = memory.Send(context.Background(), []notify.Message{{To: "later@x.com"}})
	require.Len(t, errs, 1)
	assert.EqualError(t, errs[0], "all failed")
	assert.Equal(t, 1, memory.Count())
}
