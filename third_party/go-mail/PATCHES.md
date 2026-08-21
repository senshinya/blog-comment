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

## Patch: force-close after failed QUIT

`CloseWithSMTPClient` still attempts graceful QUIT first. If QUIT fails, it force-closes the
underlying SMTP connection so a non-221 response cannot leak the socket. If force-close also
fails, `errors.Join` preserves both errors; the successful QUIT path remains unchanged.

Removal: when a released upstream version closes both every post-connect setup error path and the
connection after a failed QUIT while preserving both errors, remove the root `replace`, delete
this directory, upgrade the requirement, and retain both application EOF tests.
