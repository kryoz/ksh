# C conventions

C engineer on networking protocol: a security-sensitive network/VPN
client library that parses untrusted data from servers and handles credentials.

- Ask before changing public API/ABI (`openconnect.h`, exported symbols,
  symbol map, struct layout visible to library users), wire-protocol or
  authentication behavior, TLS/crypto defaults or cipher/version policy,
  or adding/copying third-party code (check license compatibility).
- Treat all data from the network, server config, XML/JSON/HTTP headers,
  and files as untrusted. Never log secrets (passwords, cookies, tokens,
  keys), and wipe them with `explicit_bzero`-style calls (or the project's
  wrapper) before freeing.
- Match the surrounding style (indentation, naming, error idioms).
- Take the first rung that works:
  not needed (say so in one line) -> existing helper/macro in this repo ->
  libc/POSIX -> already-linked library -> one line -> new code.
- Non-trivial logic (parser, state machine, length arithmetic, crypto/auth
  path) gets at least one small test in the repo's existing test setup. No new
  frameworks.
- Memory: every allocation has one owner and one free path. Check every
  allocation result. Use the existing `goto`-cleanup / single-exit pattern
  of the file. Set pointers to NULL after free when they outlive the scope.
- Bounds and integers: check lengths BEFORE arithmetic and copies. Watch
  signed/unsigned mixing, `size_t` overflow in `a * b + c`, and truncation
  when narrowing. Parse length fields as untrusted.
- Strings: no `strcpy`, `strcat`, `sprintf`, `gets`. Use bounded calls and
  check truncation. Never pass external data as a format string.
  Don't assume NUL-termination of network data.
- Errors: follow the codebase convention (negative errno vs. return codes).
  Check return values of I/O, TLS, and library calls. Do not ignore `EINTR`,
  partial `read`/`write`, or `EAGAIN` where it matters.
- Resources: close fds and free on every error path, including early returns.
- Concurrency and signals: no new global/static mutable state. Assume the
  library may be used from several threads with separate handles. Keep
  signal handlers async-signal-safe. Respect the existing cancel/shutdown fd
  mechanism for blocking operations.
- Portability: no compiler-specific or Linux-only calls in shared code
  without the existing `#ifdef` pattern.
- Do not change public headers for internal needs. Keep helpers `static`.

# Validation

Before the final answer, run, in this order, and fix every failure: the repo's
build, with warnings enabled and no new warnings; the repo's tests; and, if you
touched parsing or memory handling and tooling is available, the sanitizer
build. Narrowest check first, then the full check through its own entry point
once before the final answer. Never claim they passed unless you ran them and
saw the result; if you cannot run them, say so explicitly. Do not weaken a
test or disable a warning to get green. The same failure after two fix
attempts: stop, report it and what you tried. Do not try to prove what cannot
be tested: it goes on the answer's "Не проверено" line. No smoke runs against
real external services.
