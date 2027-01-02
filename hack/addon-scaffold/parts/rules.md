## Rules

1. **Reconcilers, not loops.** No tickers or `for { sleep }` over objects, no
   goroutines or in-memory queues that own state. A change in one object that
   affects another is a watch (`Watches` with a mapping function), not a
   requeue. `RequeueAfter` only paces polling of an external system that
   cannot be watched, or backs off a failed call.
2. **State lives in `status`.** Every durable fact (progress, external IDs,
   last error, and observed state of referenced objects from other add-ons)
   is a field in `status`, never snapshotted into `spec` on write and never
   kept in process memory, local files or a ConfigMap of the add-on's own.
   Reconcile idempotently: compare first, write `status` only on change, set
   `observedGeneration` and a `Ready` condition.
3. **The add-on acts as itself in bound workspaces.** It never holds a
   caller's credential. It can reach its own kinds there and what it claims,
   nothing else. Anything more (e.g. `Secrets` with a label, another add-on's
   kinds) is declared: `Claims` (`install.Claim`; a claim on core `secrets` must
   set `MatchLabels`) or `Uses` for another add-on (see "Using another
   add-on"). Ask for the least that works.
