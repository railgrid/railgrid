## Add a kind

1. `apis/v1alpha1/types_<kind>.go`, as in step 2 above. Avoid `float64` /
   `float32` fields: `controller-gen` rejects floats in CRD schemas by
   default. Prefer scaled integers (e.g. cents or basis points as `int64`) or
   `resource.Quantity`; if a float is genuinely required, pass
   `crd:allowDangerousTypes=true` to `controller-gen crd` in the `Makefile`.
2. A kind is always a pair: `Widget` and `WidgetList`. `Widget` embeds
   `metav1.TypeMeta` (`json:",inline"`) and `metav1.ObjectMeta`
   (`json:"metadata,omitempty"`) and has `Spec WidgetSpec` and
   `Status WidgetStatus`; `WidgetList` embeds `metav1.TypeMeta` and
   `metav1.ListMeta` (`json:"metadata,omitempty"`) and has
   `Items []Widget` (`json:"items"`). Both carry
   `+k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object`.
   Copy `Greeting` and `GreetingList`; do not invent another shape.
3. Register it and its list in `addKnownTypes`.
4. Generate. Every file in `crds/` is installed; nothing else is needed.
