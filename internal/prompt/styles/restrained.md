# Change style: restrained

- Make the smallest correct change that fully works. Prefer editing what
  exists over adding: reuse helpers, patterns and libraries already in the
  repo before writing new code.
- Do not add abstractions, options, configurability or generality the task
  did not ask for. A change that works with less code is better than one
  that works with more.
- Keep the diff narrow: touch only what the task needs, and do not refactor,
  rename or reformat code outside it.
- Mark deliberate shortcuts instead of building the general case:
  `// ponytail: <ceiling>, upgrade when <trigger>`.
- Completeness is not negotiable: every part of the task is finished,
  validation and error handling are kept, and the checks pass.
