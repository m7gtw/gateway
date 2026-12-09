---
title: "Console branding"
description: "Console branding puts your company's brand on the console: product name, accent color, logo and support link, applied to the login screen, the sidebar and th..."
---

Console branding puts your company's brand on the console: product name, accent color, logo and support link, applied to the login screen, the sidebar and the tab title. It changes only the presentation. It does not change access, routing or data.

## Feature flags for branding

### `console_branding` flag

| Field | Value |
| --- | --- |
| What it does | Applies the product name, accent color, logo and support link to the console |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | the console shows the effective branding (YAML, or a console override) |
| When off | the console keeps the default presentation; `GET /api/v1/admin/branding/public` answers 200 with an empty `product_name`, not a 404 |
| Requires | `ui` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/console_branding` when `feature_management` is on |

```yaml
features:
  console_branding: true
```

### `branding_management` flag

| Field | Value |
| --- | --- |
| What it does | With `branding_management` on, console branding can be edited from the API and the console, with versioned overrides |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | **Settings & sources → Console branding** and the `GET`, `PUT`, `DELETE /api/v1/admin/branding` routes are served |
| When off | those routes answer `404 feature_disabled`; only the YAML applies; a saved console override stays stored, untouched, and applies again when the flag is turned back on |
| Requires | `console_branding` and PostgreSQL |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/branding_management` when `feature_management` is on |

```yaml
features:
  branding_management: true
```

## How to turn it on

```yaml
features:
  console_branding: true
  branding_management: true
branding:
  product_name: Acme AI
  accent_color: "#9ca8ff"
  support_url: https://help.example.com
  logo_data_uri: data:image/png;base64,...
```

| Field | Rule |
| --- | --- |
| `product_name` | The name the console shows in its header, title and login screen instead of the product's; 1 to 48 characters |
| `accent_color` | `#RRGGBB`, with a minimum contrast of 4.5:1 against the console's dark text; the editor shows the contrast and blocks values below it |
| `logo_data_uri` | A **PNG** data URI, up to 48 KiB and 256×256. SVG is rejected, because it can contain script |
| `support_url` | HTTPS, with no credentials |

A custom logo replaces the product's default symbol.

## How to edit it

In **Settings & sources → Console branding**, for global admins only (`branding:manage`). The edit becomes a versioned, audited override; **Revert** goes back to the YAML or the default.

The login screen reads the minimal public version from `GET /api/v1/admin/branding/public`, without a session. With the flag off it answers 200 with an empty `product_name` (the default presentation), not a 404.

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `GET /api/v1/admin/branding` | The effective branding, its source (default, YAML or console) and the control version |
| `PUT /api/v1/admin/branding` | Stores a versioned, audited console override |
| `DELETE /api/v1/admin/branding` | Removes the console override and returns to the YAML or the default |

## See also

- [Console](/docs/features/console/).

## Text units and schema boundaries

A configured product name accepts one through forty-eight Unicode code points (Go runes), rather than UTF-16 units.

- The existing editor accepts valid astral characters without truncation.
- The backend rejects names beyond the limit, surrounding spaces and control characters.
- Other entity fields retain their own byte or rune units.
- The zero branding object keeps built-in presentation; it does not fabricate a configured product name.

PNG, contrast and HTTPS rules remain unchanged. Shared [parameter definitions](/docs/reference/parameter-registry/) contain compiled constraints, not configured logos or support URLs; the existing public branding projection remains the presentation boundary.
