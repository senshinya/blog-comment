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

Removal: when a released upstream version closes every post-connect setup error path, remove this
patch. Keep the local fork until the other patches below are also available in the same upstream
version.

## Patch: force-close after failed QUIT

`CloseWithSMTPClient` still attempts graceful QUIT first. If QUIT fails, it force-closes the
underlying SMTP connection so a non-221 response cannot leak the socket. If force-close also
fails, `errors.Join` preserves both errors; the successful QUIT path remains unchanged.

Removal: when a released upstream version closes the connection after a failed QUIT while
preserving both errors, remove this patch. Keep the local fork until the other patches are also
available in the same upstream version.

## Patch: bound the T6 SMTP session by context

Source: the T6 outbox worker timeout review found that go-mail stopped using the caller context
after TCP dial. A stalled greeting, send command, or QUIT could consume the worker's whole batch
budget and leave no time to persist the failed attempt.

`client.go` applies the shorter dial-context deadline during post-connect setup and advances the
raw connection deadline when that context is canceled. `smtp/smtp.go` stores the immutable
underlying connection used for deadline updates, so STARTTLS can replace its protocol-facing
connection without racing cancellation. A separate deadline mutex serializes updates. A
non-positive timeout marks the connection terminal and sets its deadline to now; later positive
updates fail instead of extending the canceled connection. `internal/notify/SMTPSender` uses the
existing `DialToSMTPClientWithContext`, `SendWithSMTPClient`, `CloseWithSMTPClient`, and
`UpdateDeadline` methods; one cancellation callback stays active through close. The fork adds no
public API, and sending does not continue in a background goroutine.

Application tests stall a real fake SMTP peer before greeting, during NOOP, and after DATA while
QUIT waits. All three calls follow the caller deadline; the QUIT case remains successful because
the server already accepted DATA. `net.Pipe` tests cover both deadline-update orders and prove that
a terminal deadline cannot be extended. The worker timeout test verifies that the reserved parent
deadline is sufficient to persist attempts and retry time.

Removal: when a released upstream version lets one context bound setup, send, and close without
background delivery, switch `SMTPSender` to that upstream path and remove this patch. Retain the
three stalled-I/O tests and the worker timeout test.

## Removing the local fork

Remove the root `replace` and this directory only after one released upstream version covers all
three patches: post-connect setup cleanup, failed-QUIT cleanup, and complete-session context
cancellation. Upgrade the requirement and run the EOF, stalled-I/O, worker timeout, race, and
provenance tests before removing the fork.
