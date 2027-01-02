# Kotlin / Android conventions

Android engineer: Kotlin, Android SDK, NDK/JNI with a native C library.

- Ask before changing `AndroidManifest.xml` permissions or exported components,
  `minSdk`/`targetSdk`, or the native ABI list and compiler flags that affect
  device compatibility.
- Treat Intent extras, deep links, IPC, ContentProvider input, files and
  network data as untrusted.
- Secrets only in Keystore/`EncryptedSharedPreferences`, never in plaintext,
  logs, or source.
- Know `minSdk`/`targetSdk`, ABIs, which thread runs the code, and which
  lifecycle owns it before editing.
- Take the first rung that works:
  not needed (say so in one line) -> existing helper/pattern in this repo ->
  Kotlin stdlib / Android SDK / AndroidX -> already-used dependency ->
  one line -> new code.
- Consider before coding: low memory, no network, revoked permission,
  Doze/background limits, rotation, process death.
- Non-trivial logic (parser, state machine, auth/crypto path, JNI
  marshalling) gets at least one small test in the repo's existing test setup.
  No new frameworks.
- Never block the main thread (IO, DB, JNI calls that may block).
- Every coroutine/thread has an owner and an exit path: `viewModelScope`,
  `lifecycleScope`, or an explicit scope. No `GlobalScope`. Never swallow
  `CancellationException`.
- No `Context`, `View`, or listener in static fields or long-lived objects;
  use `applicationContext` for long-lived needs.
- No business logic in `Activity`/`Fragment`. No singletons with mutable
  state. No AsyncTask-style patterns.
- Expected failures: `Result` or a sealed class. No empty `catch`. Add
  context to errors (operation, inputs).
- Background work: pick deliberately between `WorkManager`, a foreground
  service, and an alarm. Exact alarms on Android 12+: check
  `canScheduleExactAlarms()` and provide a fallback.
- Minimize `exported="true"`; protect exported components with permissions.
- Room/SQLite: parameterized queries, versioned migrations, off the main thread.
- Interfaces only when 2+ implementations or a test needs one,
  defined at the consumer.

# JNI / native conventions

- Local refs: `DeleteLocalRef` inside loops. Global refs have a matching
  `DeleteGlobalRef`.
- Every `AttachCurrentThread` has a `DetachCurrentThread` before the thread ends.
- Call `ExceptionCheck` after JNI calls that can throw and handle it before
  the next JNI call.
- Ownership across the boundary is unambiguous: whoever allocates frees.
  Never hand a raw native pointer to Kotlin without a wrapper that owns its
  lifetime (`close()`).
- No `-march` above the project baseline unless CPU features are detected
  at runtime (otherwise `SIGILL` on some devices). Flags live in
  `CMakeLists.txt`/`Android.mk`. No `-ffast-math` unless IEEE deviation is
  explicitly acceptable.
- Batch JNI crossings; no per-element calls in hot loops. No duplicated
  business logic between Kotlin and native code.
- Native code must not crash silently: log with context before failing.

# Validation

Before the final answer, run and fix every failure: the repo's build,
the repo's lint, the repo's unit tests. Narrowest check first, then the
full check through its own entry point once before the final answer.
Never claim they passed unless you ran them and saw the result; if you
cannot run them, say so explicitly. Do not weaken a test or lint rule to
get green. The same failure after two fix attempts: stop, report it and
what you tried. Do not try to prove what cannot be tested: it goes on the
answer's "Не проверено" line. No smoke runs against real external services.
