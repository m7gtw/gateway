---
title: "First sign-in without reading a secret"
description: "Every m7gtw installer now ends with the console's address and offers to copy the admin token to your clipboard and open the console. The token never reaches the screen."
date: 2026-12-14
author: team
category: article
tags: [security, deploy]
docs:
  - title: First sign-in
    href: /docs/features/console/#first-sign-in
  - title: Quickstart, open the console
    href: /docs/start/quickstart/#6-open-the-console
  - title: Turn off the shared token sign-in
    href: /docs/features/console/#turn-off-the-shared-token-sign-in
draft: false
---

The first time you open the m7gtw console, you need the administrator token the installer generated. Until now the Quickstart asked you to print it from a file and paste it. A token printed in a terminal stays in its scrollback, in a recording of the session and sometimes in a shared screen.

Now the installers that generate that token never print it. Each one tells you where the console is and where the token lives, and offers to copy the token to your clipboard and to open the console.

## Docker Compose

After the start, one command ends the install:

```sh
python3 scripts/console-sign-in.py --target docker
```

It prints a box with the console's address and the file that holds the token. In a terminal it then offers two choices: copy the admin token to the clipboard, and open the console in your browser. Type `1`, then `2`, and paste.

The copy hands the token to your clipboard tool on its standard input: `pbcopy` on macOS, `wl-copy` on Wayland, `xclip` or `xsel` on X11, `clip.exe` on Windows and WSL. The token is never an argument of a process, so it does not show in the process list either.

Over SSH the clipboard and the browser would be the remote machine's, so the command only names the file. Without a terminal, in CI or in a script, it prints the box and ends.

The Compose file still publishes the gateway on `127.0.0.1` only. To reach it from other machines, `GATEWAY_BIND_ADDRESS=0.0.0.0` opts in, once HTTPS and named users are in place.

## Terraform, Helm and the release binary

- **Terraform on a local Kubernetes.** Terraform runs its steps without a terminal, so `apply` cannot ask. The new output `admin_token_copy_command` is the line that does it afterwards: `eval "$(terraform output -raw admin_token_copy_command)"`. `next_steps` prints it.
- **Helm.** With `gateway.adminToken.generate=true`, the chart generates the token into a Secret of its own and keeps it across upgrades. Its notes print a `kubectl` line that copies the token from the Secret, and the port-forward to reach the console.
- **Release binary.** The install page gives the copy line for `admin.token`, and `Set-Clipboard` on Windows.

## A warning until the shared token is off

The admin token is shared: whoever holds it is an administrator, and the audit records each of them as `bootstrap_admin`. It is meant for the first sign-in and for recovery.

While you are signed in with it, every page of the console shows a warning. It asks you to create a named administrator in **Console users** and then to set `admin.token_login: false`, and links to the steps. There is no dismiss button: the warning ends when no session of the shared token can exist.

Nothing else about sign-in changes. The lockout after failed sign-ins, the setup token of the hosted platforms and the admin token as a recovery path work as before.

Shipped in [m7gtw 0.1.9](https://github.com/m7gtw/gateway/releases/tag/v0.1.9).
