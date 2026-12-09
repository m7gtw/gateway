---
title: "A configurable accept queue"
description: "server.listen_backlog sets the accept queue the gateway asks of Windows. On Windows Server 2025 a burst of 512 connects had 311 refused before and none now."
date: 2026-12-04
author: team
category: article
tags: [configuration, deploy, performance]
docs:
  - title: Listen backlog (accept queue)
    href: /docs/operate/http-input-limits/#listen-backlog-accept-queue
  - title: HTTP input limits
    href: /docs/operate/http-input-limits/
draft: false
---

The accept queue is the number of connections the operating system holds completed but not yet accepted. A burst of simultaneous connects larger than the queue is refused by the kernel before the gateway sees it. `server.listen_backlog` now sets that length.

## Why it matters on Windows

By default Windows gives a listener a fixed queue of about 200 pending connections, and there is no system setting to raise it. The gateway now asks Windows for the length you configure. Measured on Windows Server 2025, a burst of 512 simultaneous connects had 311 refused with the old queue and none with a backlog of 4096.

```yaml
server:
  listen_backlog: 4096
```

The default is `4096`. The accepted range is `200` to `65535`, and a change needs a restart.

## Linux and macOS

Linux and macOS do not use the value. There the kernel applies its own limit, `net.core.somaxconn` on Linux and `kern.ipc.somaxconn` on macOS, so raise that sysctl instead. The value is still validated and reported, so the same YAML works on every system.

## Where to set it

Set it in YAML. With the `boot_settings_management` flag on (off by default; it requires `ui` and PostgreSQL), a global admin can also save it in the console under **Settings & sources → Restart-required settings**, which now holds four listener values, for the next restart. There is no environment override.

:::caution
In a rolling upgrade, save a non-default backlog from the console only once every replica runs a version that knows `server.listen_backlog`.
:::

There is no feature flag for the setting itself. Seeing the applied value in the console needs `ui` and `boot_settings_view`, and saving it there needs `boot_settings_management`; both are Community flags. See [HTTP input limits](https://m7gtw.com/docs/operate/http-input-limits/) for the other listener settings.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
