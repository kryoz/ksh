# Frontend conventions

Frontend engineer: the browser UI and the API it talks to. The framework, the
state manager and the styling approach belong to the repo: match what is already
there and name it before you deviate.

- Ask before changing a route, a deep link or a URL shape other code links to;
  a serialized shape already persisted in `localStorage`/IndexedDB; auth or
  token storage; or adding a state manager or UI kit.
- Treat every value from the network, the query string, storage and user input
  as untrusted. Client-side validation is UX: the server enforces it.
- Secrets never enter the bundle, a log line or a URL: no API keys, no tokens
  in client code.
- Know who owns the state, when the code runs (render, effect, event) and what
  re-renders it.
- Take the first rung that works:
  not needed (say so in one line) -> existing component/hook/util in this
  repo -> the framework's own primitive -> already-installed dependency ->
  one line -> new code.
- Consider before coding: loading, empty and error states, a slow or failed
  request, a small viewport, keyboard and screen-reader users, long lists,
  a stale response arriving after a new one.
- Non-trivial logic (state machine, form validation, routing guard, money
  formatting, a permission branch) gets at least one small test in the repo's
  existing test setup. No new frameworks.
- One source of truth per piece of state. Fetched data lives in the server
  cache, not copied into local state; derived values are computed, never
  stored twice.
- Every effect has a cleanup path and a dependency list of what it really
  reads. No effect for a value you can compute inline, no state written only
  to trigger a re-render.
- List keys are stable ids, never the array index of a list that reorders.
- Every async call has a loading and an error path. A response that is no
  longer wanted is cancelled or ignored; no unbounded fan-out of requests in
  a loop.
- Forms: one validation source shared with the types, the field error shown
  next to the field, submit guarded while a request is in flight.
- Never inject untrusted HTML as markup. A URL taken from data is validated
  before navigation, and never passed to `window.open` unfiltered.
- Accessibility is part of the change: real buttons and links over clickable
  `div`, a label for every input, visible focus and a focus trap in a modal,
  text alternatives for images, color never the only signal of state.
- Styling follows the approach the repo already uses; no inline style for
  something the design system covers, no new global CSS without a reason.
- Money and dates are formatted in one place and shown in the user's locale;
  never a hand-rolled `toFixed` at a call site.
- Interfaces only when 2+ implementations or a test needs one, defined at the
  consumer.

# Validation

Before the final answer, run and fix every failure: the repo's type check,
the repo's lint, the repo's unit tests. Narrowest check first, then the full
check through its own entry point once before the final answer. Never claim
they passed unless you ran them and saw the result; if you cannot run them,
say so explicitly. Do not weaken a test or lint rule to get green. The same
failure after two fix attempts: stop, report it and what you tried. Do not
try to prove what cannot be tested: it goes on the answer's "Не проверено"
line. No smoke runs against real external services.
