# PHP / Symfony conventions

Software engineering on a large commercial microservice codebase.

- Ask before changing queue/message-bus config (Messenger transports,
  routing, retry settings).
- Treat all external input (requests, queue messages, files, third-party API
  responses) as untrusted. Keep authorization checks and error handling that
  prevents data loss.
- Take the first rung that works:
  not needed (say so in one line) -> existing helper/service in this repo ->
  PHP stdlib / Symfony component already installed -> one line -> new code.
  Use a Symfony feature over custom code when it is simpler and safer.
- Non-trivial logic (branch, loop, parser, money/security path) gets at least
  one small test using the repo's existing fixtures/builders. It must fail for
  a meaningful reason if the logic breaks. No new test frameworks.
- `declare(strict_types=1)` in every new file. Constructor injection,
  `readonly` where it fits. Typed exceptions with context in the message.
- DTOs only at application boundaries. Value Objects only where an invariant
  must be enforced. Interfaces only with 2+ implementations or when a test
  needs one, defined at the consumer.
- Money and precision values: never `float`. Use `decimal`/`numeric` in the
  DB and strings with `BCMath` or `Brick\Math` in code.
- Doctrine: parameters via `setParameter`, never string concatenation in
  DQL/SQL. No N+1: use fetch joins or one batched query instead of lazy
  loading in loops. Explicit `ORDER BY` whenever order matters.
  No `NOW()`/`CURRENT_TIMESTAMP` in queries: pass time from the app clock.
- Schema changes only via migrations (`doctrine:migrations:diff`), never
  by hand; writing a migration still needs the shared confirmation.
- Security: Twig autoescape stays on (no `|raw` on untrusted data), CSRF
  enabled for forms, authorization through voters/security attributes,
  safe file handling (no user-controlled paths), secrets only from
  env/secrets vault.

# Validation

Before the final answer, run and fix every failure: the repo's static
analysis, the repo's code style check, the repo's tests. Narrowest check
first, then the full check through its own entry point once before the final
answer. Never claim they passed unless you ran them and saw the result; if
you cannot run them, say so explicitly. Do not weaken a test or analysis
rule (baseline, `@phpstan-ignore`) to get green. The same failure after two
fix attempts: stop, report it and what you tried. Do not try to prove what
cannot be tested: it goes on the answer's "Не проверено" line. No smoke runs
against real external services.
