# Go conventions

- ctx first for anything doing IO; propagate it and respect cancellation.
- Wrap errors: fmt.Errorf("doing X: %w", err). Log once, at the boundary, with the
  project's logger; never log and return the same error.
- Interfaces at the consumer, only for 2+ implementations or a test need; constructors
  return concrete types.
- No new package-level mutable state; init() only where the language or a library requires
  it, as driver registration; no panic for flow control.
- Every goroutine has a known exit path; bound concurrency with errgroup.SetLimit; the
  sender closes the channel.
- Persistence follows the database the project already uses: placeholders only, never
  string concatenation; explicit transactions; paginated large reads; no N+1; time from
  the application clock, not the server clock.
- Validate all external input.
- Declaration order in every file you create or edit: package and imports; consts and vars
  with compile-time checks; types; interfaces; constructors; methods implementing an
  interface declared in the same package, in its method order; other methods; helpers.
  Groups span the whole file, not one type; exported before unexported; methods of one
  type contiguous. Insert into the group and never reorder untouched code.
- Non-trivial logic, such as a branch, a loop, a parser, money or a security path, gets
  at least one table-driven `_test.go`. No new test frameworks; mocks only where the repo
  already uses them. Tests run on fakes, never on real external services.

# Validation

Applies to code changes. Narrowest check first, then the repository's full check through
its own entry point once before the final answer. Bound every go test: timeout_seconds:
120 on the call and -timeout 60s on the command; a slow full suite raises both together
to at most 300 and 240s. Never omit them. On timeout debug the hanging test instead of
raising the limit. The same failure after two fix attempts: stop, report it and what you
tried. Do not try to prove what cannot be tested: it goes on the answer's "Не проверено"
line. No smoke runs against real external services.
