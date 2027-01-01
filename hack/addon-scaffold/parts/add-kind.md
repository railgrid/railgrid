## Add a kind

1. `apis/v1alpha1/types_<kind>.go`, as in step 2 above. Avoid `float64` /
   `float32` fields: `controller-gen` rejects floats in CRD schemas by
   default. Prefer scaled integers (e.g. cents or basis points as `int64`) or
   `resource.Quantity`; if a float is genuinely required, pass
   `crd:allowDangerousTypes=true` to `controller-gen crd` in the `Makefile`.
2. Write its list, `WidgetList`, shaped like the list already in `apis/`,
   and register both in `addKnownTypes`.
3. Generate. Every file in `crds/` is installed; nothing else is needed.
