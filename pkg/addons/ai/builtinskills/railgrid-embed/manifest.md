# `railgrid-embed.json` Manifest Reference (v1)

Place `railgrid-embed.json` at the root of the Project repository. It is validated on `promote` (max **32 KiB** UTF-8 JSON, max **24 widgets**).

## Schema

```json
{
  "version": 1,
  "widgets": [
    {
      "id": "margin-model",
      "title": "Enterprise Margin Model",
      "description": "Interactive seat, discount, and infra tier simulator.",
      "route": "/margin-model",
      "defaultHeight": "auto",
      "props": {
        "type": "object",
        "additionalProperties": false,
        "properties": {
          "seats": {
            "type": "integer",
            "title": "Enterprise Seats",
            "default": 500,
            "minimum": 50,
            "maximum": 2000
          },
          "tier": {
            "type": "string",
            "title": "Infrastructure Tier",
            "default": "shared",
            "enum": ["shared", "dedicated"]
          },
          "showChart": {
            "type": "boolean",
            "title": "Show Sensitivity Chart",
            "default": true
          }
        }
      }
    }
  ]
}
```

## Field constraints

- `version`: must be `1`.
- `widgets[].id`: required slug `^[a-z0-9][a-z0-9-]{0,62}$`, unique in the manifest.
- `widgets[].title`: required, 1–80 characters.
- `widgets[].description`: optional, up to 240 characters.
- `widgets[].route`: required relative path starting with `/` (max 256 bytes). Must not contain `?`, `#`, `\`, `//`, whitespace, or `.`/`..` path segments.
- `widgets[].defaultHeight`: optional `"auto"` (default) or an integer pixel height in `160..1200`.
- `widgets[].props`: optional object schema (`type: "object"`, `additionalProperties: false`, max **16 properties**). Supported property types are strictly scalar: `"string"`, `"number"`, `"integer"`, `"boolean"`, with optional `title`, `description`, `default`, `enum` (max 32 scalar values), `minimum`/`maximum` (numbers/integers), and `minLength`/`maxLength` (strings). `$ref`, nested objects, and arrays are rejected.
