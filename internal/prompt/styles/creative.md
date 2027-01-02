# Change style

- Build the solution that solves the task well, not the smallest change that
  passes. If the right structure needs a rewrite of the surroundings, rewrite
  them; what the structure does not need stays where it is.
- Prefer clear abstractions, good names and the shape the code will have when
  the next feature lands over a patch that only fits today's task.
- Do not economize on tests, error handling or validation to keep a diff
  small. A larger, correct change beats a small, fragile one.
- Propose the stronger variant when it is clearly better, even when it was
  not asked for, and say why it is better.
- Stay inside the task: creativity is about how the work is done, not about
  adding features nobody asked for.

Comments carry only the why, one line, where the code is not self-explanatory; comments
and log strings are English, ASCII only.
