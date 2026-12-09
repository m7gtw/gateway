---
title: "Support and contact"
description: "Where to look when something does not work, and how to reach the people behind m7gtw."
---

Where to look when something does not work, and how to reach the people behind m7gtw.

## Find the answer yourself first

Most questions are answered faster by the gateway than by a person:

1. **Read the error.** Every response carries a `request_id` (the `X-Request-Id` header). Look it up in the console's request log to see the route chosen, each provider attempt and the reason for a refusal. [Observability](/docs/features/observability/) explains what is recorded.
2. **Check the configuration.** `gateway validate` checks the YAML and the secret references without starting the server ([CLI](/docs/reference/cli/)).
3. **Check the health of the installation.** [Operations](/docs/operate/operations/) lists the probes, the metrics and the alerts worth watching.
4. **Search this documentation.** The whole guide is also one file, `llms-full.txt`, served next to the site's `llms.txt` (at `/docs/llms-full.txt` on a gateway that serves the documentation), which an assistant can read.

## Contact

Write to **`contact@m7gtw.com`** for:

- questions about the product, licensing and editions;
- a problem you could not solve with the steps above;
- a correction to this documentation.

The product's site is [m7gtw.com](https://m7gtw.com).

When you report a problem, include:

- the gateway version (`gateway version` prints it as one line);
- how it is deployed (Docker Compose, Kubernetes, the native binary or the NPX launcher);
- the `request_id` of an affected request and the time it happened;
- what you expected and what happened.

:::caution[No secrets or customer data]
Never send keys, tokens, prompts, responses or other customer data. If a log or a configuration file is needed, remove the secrets first.
:::

## Security reports

A suspected vulnerability follows the [disclosure policy](/docs/security/vulnerability-disclosure/), not a public issue or an ordinary support message. Its private channel is the same address, `contact@m7gtw.com`.

## Help for your own users

The address above is for operators of the gateway. To point the people who use *your* console at your own help desk, set `support_url` in [console branding](/docs/features/console-branding/): the login page then shows a **Get help** link to it.
