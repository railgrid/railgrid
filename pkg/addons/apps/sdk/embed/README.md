# `@railgrid/embed`

Zero-dependency browser SDK for connecting embedded Railgrid Projects to Work Suite hosts (Documents and Slides) over `railgrid.embed.v1`.

## Quick start

```ts
import { connectRailgridEmbed } from '@railgrid/embed';

const embed = connectRailgridEmbed();

embed.onInit((state) => {
  document.documentElement.dataset.theme = state.theme;
  applyProps(state.props);
});

embed.onThemeChange((theme) => {
  document.documentElement.dataset.theme = theme;
});

embed.onPropsChange((props) => {
  applyProps(props);
});

const stopResize = embed.enableAutoHeight();
```

When opened directly outside an iframe (`embed.isEmbedded === false`), all methods safely degrade to no-ops so the application continues working standalone.
