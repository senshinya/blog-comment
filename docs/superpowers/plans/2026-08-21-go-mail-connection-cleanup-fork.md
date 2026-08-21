# go-mail v0.8.1 Connection Cleanup Fork Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Vendor a minimal, license-complete go-mail v0.8.1 runtime fork that closes every owned socket and lets the T6 outbox worker bound the complete SMTP session.

**Architecture:** The root module continues importing `github.com/wneessen/go-mail`, while a version-scoped local `replace` targets a runtime-only snapshot under `third_party/go-mail`. The final fork contains three patches: `DialToSMTPClientWithContext` closes failures before ownership transfer, `CloseWithSMTPClient` force-closes after a failed `QUIT`, and the existing deadline API interrupts greeting, send, and close when the T6 Sender context expires. The third patch changes `client.go` and `smtp/smtp.go` without adding a public API. Application-level fake SMTP tests cover EOF cleanup and stalled I/O.

**Tech Stack:** Go 1.25+, go-mail v0.8.1, Go modules `replace`, TCP fake SMTP integration tests.

---

### Task 1: Snapshot go-mail and close failed post-connect connections

**Files:**
- Create: `third_party/go-mail/` runtime source snapshot, including required `internal/dkim`,
  `internal/ntlm`, and `internal/pkcs7` packages, module files, licenses, and `PATCHES.md`
- Modify: `third_party/go-mail/client.go`, `third_party/go-mail/smtp/smtp.go`, `internal/notify/smtp.go`,
  `go.mod`, and possibly `go.sum`
- Test: `internal/notify/smtp_test.go`

- [ ] **Step 1: Add the failing socket-closure test**

Add `io` to the imports in `internal/notify/smtp_test.go`, then add:

```go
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
```

- [ ] **Step 2: Run the test against upstream v0.8.1 and verify RED**

Run:

```bash
env -u GOROOT go test ./internal/notify/ -run TestSMTPSender_ClosesConnectionWhenAuthenticationSetupFails -count=1 -v
```

Expected: FAIL because `peerErr` is a read timeout, not `io.EOF`. The Sender error must already report SMTP connection/auth discovery failure.

- [ ] **Step 3: Create the exact runtime-only v0.8.1 snapshot**

This is a mechanical copy; do not copy tests, examples, docs, CI, assets, or testdata:

```bash
fork_src=/Users/shinya/.gvm/pkgsets/go1.26.1/global/pkg/mod/github.com/wneessen/go-mail@v0.8.1
mkdir -p third_party/go-mail/smtp third_party/go-mail/log third_party/go-mail/LICENSES \
  third_party/go-mail/internal/dkim third_party/go-mail/internal/ntlm third_party/go-mail/internal/pkcs7
find "$fork_src" -maxdepth 1 -type f -name '*.go' ! -name '*_test.go' -exec cp '{}' third_party/go-mail/ ';'
find "$fork_src/smtp" -maxdepth 1 -type f -name '*.go' ! -name '*_test.go' -exec cp '{}' third_party/go-mail/smtp/ ';'
find "$fork_src/log" -maxdepth 1 -type f -name '*.go' ! -name '*_test.go' -exec cp '{}' third_party/go-mail/log/ ';'
find "$fork_src/internal/dkim" -maxdepth 1 -type f -name '*.go' ! -name '*_test.go' -exec cp '{}' third_party/go-mail/internal/dkim/ ';'
find "$fork_src/internal/ntlm" -maxdepth 1 -type f -name '*.go' ! -name '*_test.go' -exec cp '{}' third_party/go-mail/internal/ntlm/ ';'
find "$fork_src/internal/pkcs7" -maxdepth 1 -type f -name '*.go' ! -name '*_test.go' -exec cp '{}' third_party/go-mail/internal/pkcs7/ ';'
cp "$fork_src/go.mod" "$fork_src/go.sum" "$fork_src/LICENSE" third_party/go-mail/
cp "$fork_src"/LICENSES/*.txt third_party/go-mail/LICENSES/
chmod -R u+w third_party/go-mail
```

Verify 20 root runtime Go files, 10 SMTP files, 3 log files, 3 DKIM files, 7 NTLM files,
1 PKCS#7 file, zero tests, both module files, the root license, and 3 license texts:

```bash
test "$(find third_party/go-mail -maxdepth 1 -type f -name '*.go' | wc -l | tr -d ' ')" = 20
test "$(find third_party/go-mail/smtp -maxdepth 1 -type f -name '*.go' | wc -l | tr -d ' ')" = 10
test "$(find third_party/go-mail/log -maxdepth 1 -type f -name '*.go' | wc -l | tr -d ' ')" = 3
test "$(find third_party/go-mail/internal/dkim -maxdepth 1 -type f -name '*.go' | wc -l | tr -d ' ')" = 3
test "$(find third_party/go-mail/internal/ntlm -maxdepth 1 -type f -name '*.go' | wc -l | tr -d ' ')" = 7
test "$(find third_party/go-mail/internal/pkcs7 -maxdepth 1 -type f -name '*.go' | wc -l | tr -d ' ')" = 1
test "$(find third_party/go-mail -type f -name '*_test.go' | wc -l | tr -d ' ')" = 0
test -f third_party/go-mail/go.mod
test -f third_party/go-mail/go.sum
test -f third_party/go-mail/LICENSE
test "$(find third_party/go-mail/LICENSES -type f -name '*.txt' | wc -l | tr -d ' ')" = 3
```

- [ ] **Step 4: Route to the unmodified snapshot and prove it remains RED**

Move `github.com/wneessen/go-mail v0.8.1` from the indirect block into the direct `require` block in root `go.mod`, remove `// indirect`, and add:

```go
replace github.com/wneessen/go-mail v0.8.1 => ./third_party/go-mail
```

Run Step 2 again. Expected: the same timeout-based FAIL, proving the unpatched local snapshot preserves upstream behavior.

- [ ] **Step 5: Apply the originally approved dial-ownership patch**

In `third_party/go-mail/client.go`, immediately after the successful dial error check, add:

```go
	connectionOwned := true
	defer func() {
		if connectionOwned {
			_ = connection.Close()
		}
	}()
```

At the successful end of `DialToSMTPClientWithContext`, immediately before returning, add:

```go
	connectionOwned = false
	return client, nil
```

Do not change deadline setup, SMTP client construction, logging, EHLO, STARTTLS, AUTH, fallback ports, or successful shutdown.

- [ ] **Step 6: Document provenance and removal**

Create `third_party/go-mail/PATCHES.md`:

```markdown
# Local patches to github.com/wneessen/go-mail

Upstream baseline: `v0.8.1`.

This directory contains only the runtime Go sources and license files required to build the
module. Tests, examples, documentation, CI files, assets, and testdata remain in the upstream
repository.

## Patch: close post-connect dial failures

`client.go` keeps ownership of the raw connection while `DialToSMTPClientWithContext` performs
deadline setup, SMTP client construction, EHLO, STARTTLS, and authentication. Any error before a
fully configured `smtp.Client` is returned closes that connection. The success path transfers
ownership unchanged to the upstream client.

The patch does not alter public APIs, SMTP commands, TLS policies, authentication selection,
timeouts, message encoding, or successful connection shutdown.

Removal: when a released upstream version closes every post-connect error path, remove the root
`replace`, delete this directory, upgrade the requirement, and retain the application EOF test.
```

- [ ] **Step 7: Verify GREEN and fork integrity**

Run the test from Step 2. Expected: PASS; the peer observes `io.EOF` before its deadline.

Compile the nested module:

```bash
(cd third_party/go-mail && env -u GOROOT go test ./...)
```

Expected: all runtime packages compile.

Compare the fork with upstream. In the final implementation, `client.go` may differ only in the three documented lifecycle patches, while `smtp/smtp.go` may differ only by the immutable deadline connection. Every other runtime file must remain byte-identical:

```bash
fork_src=/Users/shinya/.gvm/pkgsets/go1.26.1/global/pkg/mod/github.com/wneessen/go-mail@v0.8.1
diff -u "$fork_src/client.go" third_party/go-mail/client.go
find "$fork_src" -maxdepth 1 -type f -name '*.go' ! -name '*_test.go' ! -name 'client.go' -exec sh -c 'cmp "$1" "third_party/go-mail/$(basename "$1")"' _ '{}' ';'
diff -u "$fork_src/smtp/smtp.go" third_party/go-mail/smtp/smtp.go
find "$fork_src/smtp" -maxdepth 1 -type f -name '*.go' ! -name '*_test.go' ! -name 'smtp.go' -exec sh -c 'cmp "$1" "third_party/go-mail/smtp/$(basename "$1")"' _ '{}' ';'
find "$fork_src/log" -maxdepth 1 -type f -name '*.go' ! -name '*_test.go' -exec sh -c 'cmp "$1" "third_party/go-mail/log/$(basename "$1")"' _ '{}' ';'
find "$fork_src/internal/dkim" -maxdepth 1 -type f -name '*.go' ! -name '*_test.go' -exec sh -c 'cmp "$1" "third_party/go-mail/internal/dkim/$(basename "$1")"' _ '{}' ';'
find "$fork_src/internal/ntlm" -maxdepth 1 -type f -name '*.go' ! -name '*_test.go' -exec sh -c 'cmp "$1" "third_party/go-mail/internal/ntlm/$(basename "$1")"' _ '{}' ';'
find "$fork_src/internal/pkcs7" -maxdepth 1 -type f -name '*.go' ! -name '*_test.go' -exec sh -c 'cmp "$1" "third_party/go-mail/internal/pkcs7/$(basename "$1")"' _ '{}' ';'
```

- [ ] **Step 8: Run all gates**

```bash
env -u GOROOT gofmt -w internal/notify/smtp_test.go third_party/go-mail/client.go
env -u GOROOT gofmt -l .
env -u GOROOT go vet ./...
env -u GOROOT golangci-lint run ./...
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' go test -race -count=1 -p 1 ./...
env -u GOROOT go mod tidy -diff
git diff --check
```

Expected: formatter lists nothing after `-w`; vet exits 0; lint reports `0 issues.`; every package passes under race; tidy has no diff; whitespace check is clean.

- [ ] **Step 9: Commit**

```bash
git add go.mod go.sum internal/notify/smtp_test.go third_party/go-mail
git commit -m "fix(notify): fork go-mail to close failed SMTP connections"
```

Confirm `git status --short` is empty. Self-review against the design: runtime-only snapshot, complete applicable licenses, exact v0.8.1 provenance, three documented patches, unchanged TLS/Auth behavior, and no fork API additions.

### Review follow-up: failed QUIT, version-scoped replace, and image licenses

The executed implementation above was subsequently reviewed for shutdown ownership and release packaging. Apply and verify this focused follow-up without rewriting the original RED/GREEN history:

- [ ] Extend the fake SMTP server with a failed-`QUIT` mode that returns a non-221 response and waits for peer closure. Add `TestSMTPSender_ClosesConnectionWhenQuitFails`; first observe RED as a read timeout, then make `CloseWithSMTPClient` force-close after `Quit` fails and observe GREEN as `io.EOF`. Preserve a simultaneous close error with `errors.Join`; leave successful `QUIT` unchanged.
- [ ] Update `PATCHES.md` with the two ownership fixes. The later T6 follow-up adds the third session-deadline patch and its separate removal condition.
- [ ] Scope the root replacement to `github.com/wneessen/go-mail v0.8.1`, prove `go mod tidy -diff` is empty, and use `go list -m -json github.com/wneessen/go-mail` to confirm the selected version resolves to the local directory.
- [ ] Copy `third_party/go-mail/LICENSE` and `third_party/go-mail/LICENSES/` into `/licenses/go-mail/` in the final image. Keep the module-metadata-only cache-layer copy before `go mod download`; if Docker is unavailable locally, statically verify every source path and leave the real image build to CI.
- [ ] Re-run the cache-layer temporary-directory equivalent, nested-module compilation, targeted SMTP race test, root formatter/vet/lint/full DB race gates, tidy diff, and whitespace check.
- [ ] Re-run provenance checks using the final boundary above: `client.go` contains the three documented lifecycle changes, `smtp/smtp.go` contains the immutable deadline connection, and all other runtime sources and copied module/license files remain byte-identical to v0.8.1.

### Review follow-up: T6 complete-session deadline

The T6 outbox worker reserves part of each batch timeout for updating attempts and committing the
transaction. The Sender context must therefore end before the parent batch context, including when
SMTP stalls during setup or shutdown.

- [ ] Add fake SMTP modes that stall before the 220 greeting, during NOOP, and after DATA succeeds
  while QUIT receives no response. First verify that each call follows the longer fixed client
  timeout. After the fix, each call must follow the shorter context deadline. The stalled-QUIT test
  must return nil for the delivered message.
- [ ] In `SMTPSender`, work with the concrete SMTP client returned by
  `DialToSMTPClientWithContext`. Keep one `context.AfterFunc` active through
  `SendWithSMTPClient` and `CloseWithSMTPClient`; cancellation calls the existing
  `smtp.Client.UpdateDeadline(0)`. Sending remains synchronous.
- [ ] In the fork, set the post-connect setup deadline from the shorter dial context and interrupt
  canceled setup through the raw connection. Store an immutable `deadlineConn` when constructing
  `smtp.Client`, then make the existing `UpdateDeadline` use that connection without taking the
  command mutex. Protect deadline state with a separate mutex. A non-positive timeout marks the
  connection terminal before setting its deadline to now; reject later positive updates so
  `checkConn` cannot revive a canceled connection. STARTTLS may replace `conn`, but it continues to
  use `deadlineConn` underneath.
- [ ] Add deterministic `net.Pipe` tests for both update orders. A positive update followed by a
  terminal update must expire immediately; a terminal update followed by a positive update must
  reject the extension and leave a subsequent NOOP unable to block.
- [ ] Do not add `mail.Client.SendWithContext`, `smtp.Client.UpdateDeadlineAt`, or another public
  fork API. Preserve `IsDelivered` priority, aggregate errors, setup cleanup, failed-QUIT cleanup,
  TLS policy, authentication, and encoding.
- [ ] Update the design and `PATCHES.md`, then run repeated targeted race tests, all nested fork
  packages under race and vet, root full race/vet/lint, both tidy diffs, whitespace checks, and the
  two-file provenance comparison.
