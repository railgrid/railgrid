## Add a kind

1. `apis/v1alpha1/types_<kind>.go`, as in step 2 above.
2. Register it and its list in `addKnownTypes`.
3. Generate. Every file in `crds/` is installed; nothing else is needed.
