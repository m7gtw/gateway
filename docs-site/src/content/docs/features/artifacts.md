---
title: "Artifacts"
description: "Artifacts let an agent publish a page: a self-contained HTML report, a dashboard or a Markdown document. The agent calls a tool of the gateway's own MCP serv..."
---

Artifacts let an agent publish a page: a self-contained HTML report, a dashboard or a Markdown document. The agent calls a tool of the gateway's own MCP server, the gateway stores the page and answers with a link, and people open the link behind the console sign-in. The page runs in a sandboxed viewer that cannot reach the network, the console or anyone's session.

- **Who publishes:** a key bound to a console user that holds the scope `mcp:artifacts`, which a global administrator grants. Only a global administrator changes such a key's owner or rotates it, now or on a schedule, because its secret acts as its owner. The page belongs to that user, and to the key's team and organization.
- **Who reads:** the owner, invited users of the same organization, the page's team or its whole organization, as the owner chooses. Nobody outside the organization ever sees, finds or opens a page.
- **Public links** exist but are off by default (`artifacts.public_links: false`).
- **Edition:** [Enterprise](/docs/operate/editions/).

## `artifacts` flag

| Field | Value |
| --- | --- |
| What it does | Serves five artifact tools on the gateway's own MCP server, `m7gtw`, stores the pages, and serves them in the viewer at `/artifacts/view/{id}` |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | `/v1/mcp/servers/m7gtw/mcp` lists the artifact tools to keys that hold `mcp:artifacts` and are bound to a console user; with `m7gtw` in `mcp_execution.composition.servers` they are also on `/v1/mcp` as `m7gtw__artifact_*`; the library, settings and viewer routes answer; no upstream server may use the ID `m7gtw` |
| When off | no artifact tool is listed, and the library, settings and viewer routes answer 404; stored pages and a stored console override are kept for when it is turned back on |
| Requires | `mcp_ingress`, `console_users` and `identity_ownership` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/artifacts` when `feature_management` is on |

```yaml
features:
  mcp_registry: true
  mcp_execution: true
  mcp_ingress: true
  console_users: true
  identity_ownership: true
  artifacts: true
```

## Connect an agent

1. Turn on the flags above, in YAML or in **Settings & sources**. Set `mcp_execution.ingress.public_url` to the address people use, so the links the tools return are absolute.
2. A global administrator creates a key on the **Keys** page: owner the console user the agent publishes as, a team that user belongs to, **MCP discovery and execution**, and **Artifacts (mcp:artifacts)**. With the API: `POST /api/v1/admin/keys` with `"owner": {"kind": "user", "id": "<user ID>"}` and the scopes `mcp:read`, `mcp:execute` and `mcp:artifacts`. The secret is shown once; hand it to the user.
3. Export the key and add the server to the client. Replace `gateway.example.com` with your gateway; the **Artifacts** page of the console shows these lines with your address filled in.

   ```sh
   export M7GTW_KEY=gw_...
   ```

   Claude Code:

   ```sh
   claude mcp add --transport http m7gtw https://gateway.example.com/v1/mcp/servers/m7gtw/mcp \
     --header "Authorization: Bearer $M7GTW_KEY"
   ```

   Codex:

   ```sh
   codex mcp add m7gtw --url https://gateway.example.com/v1/mcp/servers/m7gtw/mcp \
     --bearer-token-env-var M7GTW_KEY
   ```

   Cursor, in `~/.cursor/mcp.json`:

   ```json
   {"mcpServers": {"m7gtw": {"url": "https://gateway.example.com/v1/mcp/servers/m7gtw/mcp",
     "headers": {"Authorization": "Bearer ${env:M7GTW_KEY}"}}}}
   ```

   OpenCode, in `opencode.json`:

   ```json
   {"mcp": {"m7gtw": {"type": "remote", "url": "https://gateway.example.com/v1/mcp/servers/m7gtw/mcp",
     "headers": {"Authorization": "Bearer {env:M7GTW_KEY}"}}}}
   ```

4. Ask the agent: "publish a one-page HTML summary of this repository as an artifact". It calls `artifact_publish` and answers with the link. Open it: the console asks you to sign in if you are not.

If the client says the server is unavailable, the key has no owner or no `mcp:artifacts` (step 2). If `artifact_publish` is missing from the list, the user's role cannot publish (a team viewer reads only).

## Tools

| Tool | What it does | Needs |
| --- | --- | --- |
| `artifact_publish` | Publish a page: `title`, `format` (`html` or `markdown`), `content`; optional `artifact_id` to update one of yours in place (same ID and link), `visibility`, `share_with` (users to invite, replacing the list) and `idempotency_key` | `artifacts:publish` |
| `artifact_list` | The pages you can open: `view` `mine` (default), `shared` (others' pages shared with you) or `managed` (every page you manage); `limit` 1 to 50 | every role |
| `artifact_find` | The pages you can open whose title contains `query`, case folded | every role |
| `artifact_share` | Change who opens one of your pages: `visibility`, `add_users`, `remove_users` (e-mail or user ID) | `artifacts:share`, or `artifacts:manage` to restrict a page you manage |
| `artifact_delete` | Delete one of your pages, or one you manage | `artifacts:publish` or `artifacts:manage` |

Each result is the page's metadata: its ID, title, format, visibility, owner, size, version, dates, its `link`, and, for its owner and its managers, the invited users, the public link and its view count. Content is never in a result.

With [`mcp_apps`](/docs/features/mcp-ingress/#mcp-apps) on, `resource_uri` names the page as an MCP App resource, `ui://artifacts/{id}`, and `resources/list` lists it. A page whose content is larger than `mcp_execution.apps.max_resource_bytes` has no `resource_uri` and is not listed, because a host would be refused its document; it still opens in the viewer. A Markdown page is rendered before it is served, so one close to the bound can still be refused when read.

A retried publish with the same `idempotency_key` and the same content returns the same page (`reused: true`) and writes nothing; the key with other content is refused with `idempotency_conflict`. A key holds for 24 hours: after that a publish with it makes a new page, and the gateway forgets expired keys of every user once a minute. An update with `artifact_id` keeps the ID and the link and raises `version`.

The tools declare their [annotations](https://modelcontextprotocol.io/specification/2025-11-25/server/tools#tool-annotations) in `tools/list`, so a client can tell reads from writes: `artifact_list` and `artifact_find` are `readOnlyHint: true` and `destructiveHint: false`; `artifact_publish`, `artifact_share` and `artifact_delete` are `readOnlyHint: false` and `destructiveHint: true`, because a publish with `artifact_id` replaces a page's content and a share can remove invited users or narrow the visibility. All five are `idempotentHint: true` and `openWorldHint: false`.

With [`mcp_request_replay`](/docs/features/trace-explorer/#the-gateways-own-mcp-server) on, a recorded call replays only for the two reads, and runs as the operator who replays it: that user's own pages and those shared with them, never the original caller's. A replayed publish, share or delete is refused with `409 content_not_replayable` and changes nothing.

## Who opens a page

| Visibility | Who opens it in the console |
| --- | --- |
| `private` (the default) | its owner and the users it is shared with |
| `team` | also every member of the page's team (the key's team when it was published) |
| `organization` | also every console user of the page's organization |
| `public` | also anyone with the public link, without signing in, while `public_links` is on |

Invited users are console users of the page's organization, named by e-mail or user ID, at most `max_invites`. A user of another organization is refused like a user that does not exist (`unknown_user`). There is no "everyone on the gateway": the widest signed-in audience is the organization.

An invitation counts only while the invitee belongs to the page's organization. A user moved to another organization, by the console, the API, a directory sync or any other path, no longer opens, lists, finds or reads the page anywhere, and is no longer counted among its invitees. A move through the console or the API also deletes the invitations, so moving back does not restore them.

Managers see every page in their scope: a global administrator every page, an organization admin its organization's. A manager restricts or deletes a page it does not own, and never widens one: it may remove invited users or narrow the visibility, but a share that invites anyone the page did not already have, even in place of someone removed, or that raises the visibility is refused with `manager_widens`. A missing page and a page you may not open answer the same 404.

### Audience caps

`max_audience` caps every page, and `audience_caps` caps the pages of one organization or team more narrowly: `none`, `users`, `team`, `organization` or `public`. A share over the cap is refused when asked (`audience_over_cap`).

A cap set later than a share does not rewrite the page: the page stops opening for its audience, stays visible to its owner and its managers marked `over_cap`, and opens again when the owner narrows it or the cap is raised. A public page counts as its organization in the console; its link also needs the public cap.

## The viewer

`/artifacts/view/{id}` answers a shell document with no script of its own. The shell frames the page twice:

1. The shell sends `Content-Security-Policy: default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; font-src data:; media-src data: blob:; base-uri 'none'; form-action 'none'; frame-src 'none'; frame-ancestors 'none'; sandbox allow-scripts`, `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer` and `Cache-Control: private, no-store`.
2. An outer `srcdoc` frame holds only a meta policy, the same as the shell's without `frame-ancestors` and `sandbox`.
3. The inner frame, `sandbox="allow-scripts"` with `referrerpolicy="no-referrer"`, holds the page.

The page's scripts run with an opaque origin: no `fetch` or other network request, no cookie or storage, no access to the console or its parent, no form, popup, top navigation or nested frame.

Images, fonts and media load only from `data:` and `blob:` URLs, so a page must inline what it shows. A Markdown page is rendered as text: headings, lists, quotes, code and emphasis, every other character, HTML included, shown as written, in a frame that runs no script.

The console's session cookie is `SameSite=Strict`, so a link opened from another site (a chat or an e-mail) arrives without it. The viewer then answers "Sign in to open this page" with **Continue**, which opens the same link with your session; the answer is the same for every ID.

In the console, **Artifacts** lists your pages, the pages shared with you and, for a manager, the organization's, as a table on a wide screen and as cards on a phone. Each opens in its own tab; **Share** and **Delete** act on your own pages. **Share** opens a dialog with the visibility, a field to invite people by e-mail or user ID and the list of people already invited, each with **Remove**.

## Public links

With `public_links: true` and `max_audience: public`, an owner shares a page as `public` and gets `public_url`, `/artifacts/public/{token}`, a link anyone opens without signing in, in the same viewer. The link changes when the page leaves `public` and comes back; sharing it as public again keeps it.

Each view is counted (`public_views`). Views are limited to `public_views_per_minute` per client on each replica (`429` past it): an IPv4 address, or an IPv6 client's whole `/64`, which one host holds. The address is kept only in memory for the minute, never logged or stored. At most 100,000 clients are tracked in a minute; past that the oldest one is forgotten to make room, so a flood of addresses never locks new readers out.

Turning `public_links` off revokes every public link at once: the stored links are deleted, and turning it on again brings none back. A cap that drops below `public` (`max_audience` or an organization's or team's `audience_caps`) revokes the links of the pages it covers the same way.

A change from the settings revokes them in the same transaction as the policy; a change of the YAML, within a minute of the gateway running with it. Each revoked link is audited as `artifacts.public_link_revoked` with the page's organization. The page keeps its visibility; its owner shares it as `public` again for a new link. Members of the organization still open the page in the console.

### Rolling deploys

During a rolling deploy, replicas run two versions of the policy for a while (its `public_links`, `max_audience` and `audience_caps`). Every replica refuses a link its own policy disallows on each view. Only the newest policy revokes links: the one with the latest epoch among the policies some replica ran in the last five minutes. It revokes every link it disallows, whichever policy made it.

A policy's epoch is the database time it last became the deployed policy, kept in the database:

- A policy first run takes the time of its first replica, so a new deploy is the newest at once.
- A settings change makes its policy the newest as it commits.
- A deploy that goes back to an earlier policy makes it the newest again as soon as its first replica runs: a replica that loads a policy after a later one was deployed, at its start or when its YAML changes, gives it a new epoch, once for all its replicas.
- A policy that has run for five minutes with no replica on a later one takes a new epoch as well.

So a replica still on the policy a deploy is leaving never revokes a link the new policy allows, and a deploy back to a policy that disallows links revokes the links the other one made at once, for good.

A replica that loaded its policy before the later one was deployed, as the replicas a deploy replaces did, keeps the earlier epoch, even when its first background job runs late. A replica that restarts on the earlier policy in the middle of a deploy is taken for a deploy that goes back to it: until that deploy finishes, the earlier policy is the newest and revokes the links it disallows.

Reverting the settings to the YAML (`DELETE`) revokes nothing in its transaction, because during a rolling deploy of the YAML the replicas do not all run the same YAML policy. Each replica goes back to its own, with the epoch it had, or a new one if the replica started while the settings held the policy. Five minutes after the last replica ran the stored policy, the newest YAML policy still run revokes the links it disallows.

## Storage

Pages are kept in the database by default, with their size and SHA-256.

An object store keeps the content in a private bucket instead: the gateway writes, reads and deletes every object itself, after its own access check, and never hands out an object URL. The credentials come from the environment, as for the [log destinations](/docs/features/observability/#log-destinations): AWS SigV4 sources for S3 and S3-compatible stores, Google Application Default Credentials for Cloud Storage and Microsoft Entra ID for Azure Blob.

```yaml
artifacts:
  storage:
    location: object_store
    object_store:
      engine: s3
      bucket: m7gtw-artifacts
      region: eu-west-1
      prefix: pages/
      credential: auto
```

`artifacts.storage` is read at start; a restart applies a change. Each page records where its content is, so a change applies to new content and old pages in the database keep opening.

A page whose content is in an object store is read from the store configured now, whatever store it was written to: a configuration that reaches the same bucket another way, or a bucket its objects were copied to, keeps it opening. With no object store configured, or an object the store configured now does not hold, it answers 503 until its owner publishes it again, which writes the content where storage now says.

Each write gets an object name of its own, and unchanged content is not written again. An object an update replaced, or a deleted page's object, is deleted at once; if the store refuses, the object is retried every minute and counted as `failed` on the settings page and in `gateway_artifact_pending_objects`. A write whose page was never committed is found and deleted the same way.

Every object is recorded with the store that holds it, an ID of the bucket the configuration reaches (`storage.store` in the settings), never a credential or the prefix.

The ID is the same for every spelling of one bucket: a trailing slash, the case of the host or a default port changes nothing, nor, for S3, the default endpoint written out or a VPC endpoint (an AWS bucket's name is unique in its partition), nor, for Cloud Storage, a `googleapis.com` endpoint. Objects recorded before stores were belong to the store configured now.

Deletes never cross stores. After a change to another bucket, the objects of the previous one are never deleted from the new one and never dropped: they stay pending, and the settings (`objects.orphaned`) and `gateway_artifact_pending_objects{state="orphaned"}` count them; `objects.other_store_pages` counts the pages whose object is there. A publish or a delete succeeds all the same. The names are in the pending objects of the [data inventory](/docs/security/data-inventory/).

To move to another bucket:

1. Copy the objects of the old bucket to the new one, with the same names, and point `artifacts.storage` at the new one; restart.
2. In the console, **Artifacts**, **Objects**, choose **Adopt** next to the old store (or `POST /api/v1/admin/artifacts/objects/adopt` with its `store` ID). The pages and objects recorded there are bound to the new store, a batch of 1,000 rows a transaction, each audited as `artifacts.objects_adopted`; a second adoption changes nothing.
3. The sweep then deletes the adopted objects still waiting for deletion from the new bucket, and deleting a page deletes its object there. Delete the old bucket.

Without a copy, delete the old store's objects in that store; adopting them then clears them from the list, since the sweep finds them gone from the new one.

**Objects**, for the global operator who edits the settings (`features:manage`), lists every object waiting for deletion with its store, name, size and since when.

- **Delete** deletes one of the store configured now at once (audited as `artifacts.object_deleted`), while the sweep would retry it within a minute.
- An object a page still holds stays in the store and its record is only forgotten (`forgotten: true`, audited as `artifacts.object_forgotten`).
- The audit row is written in the statement that clears the record, so a failed call leaves the record for a retry and a retry leaves one row.
- A write recorded less than five minutes ago may still be committed by its publish and is refused with `409`.

| Field | Default | Values |
| --- | --- | --- |
| `storage.location` | `database` | `database`, `object_store` |
| `storage.object_store.engine` | none | `s3` (with `endpoint` for an S3-compatible store), `gcs`, `azure_blob` |
| `storage.object_store.bucket` | none | the bucket, for `s3` and `gcs` |
| `storage.object_store.region` | none | the AWS region, for `s3` |
| `storage.object_store.prefix` | empty | a relative object name prefix |
| `storage.object_store.credential` | `auto` | `s3`: `auto`, `env`, `web_identity`, `container`, `cli`; `azure_blob`: `auto`, `client_secret`, `workload_identity`, `managed_identity` |
| `storage.object_store.profile` | none | an AWS CLI profile, for `s3` with `cli` |
| `storage.object_store.account_url` | none | `https://<account>.blob.core.windows.net`, for `azure_blob` |
| `storage.object_store.container` | none | the container, for `azure_blob` |
| `storage.object_store.endpoint` | none | an S3-compatible or Cloud Storage endpoint; `https`, or `http` on loopback with `allow_insecure_http` |
| `storage.object_store.allow_insecure_http` | `false` | allow `http` on a loopback endpoint |

## Configuration

The `artifacts` block, without `storage`, is the base of a runtime policy. The console (**Artifacts**, **Settings**) or `PUT /api/v1/admin/artifacts/settings` replaces it as a whole; it applies from the next request on every replica, with no restart, and `DELETE` returns to the YAML. `GET /api/v1/admin/artifacts/settings` shows the policy in force, the source of each value (`default`, `yaml` or `console`), the storage and its pending objects.

| Field | Default | Bounds | What it does |
| --- | --- | --- | --- |
| `public_links` | `false` | `true`, `false` | Allows the `public` visibility; off, no page can be made public and every public link stops |
| `max_content_bytes` | `3145728` (3 MiB) | 1024 to 10485760 | UTF-8 bytes of one page's content |
| `max_title_chars` | `200` | 1 to 1000 | Characters of a title |
| `max_per_user` | `200` | 1 to 100000 | Pages one console user owns |
| `max_invites` | `100` | 0 to 1000 | Users one page is shared with |
| `max_audience` | `organization` | `none`, `users`, `team`, `organization`, `public` | The widest audience of any page; `public` applies only with `public_links` |
| `audience_caps.organizations` | `{}` | at most 1000 IDs | A narrower cap per organization ID |
| `audience_caps.teams` | `{}` | at most 1000 IDs | A narrower cap per team ID |
| `calls_per_minute` | `60` | 1 to 10000 | Artifact tool calls per key per minute, every replica together, on top of the key's own limits |
| `public_views_per_minute` | `60` | 1 to 100000 | Views of public links per client (an IPv4 address or an IPv6 `/64`) per minute, on each replica |
| `max_concurrent_large_publishes` | `4` | 1 to 64 | `artifact_publish` messages over 72 KiB one replica reads at once; one more waits as long as an MCP operation waits for its slot, then is refused with `503 artifact_publish_busy` |
| `max_large_publishes_per_key` | `2` | 1 to 32 | Of those, how many one key holds at once on a replica, and never more than half of `max_concurrent_large_publishes`, rounded up, so one key's publishes never take every slot; one more of the same key's waits, then is refused the same way |

```yaml
artifacts:
  public_links: false
  max_content_bytes: 3145728
  max_title_chars: 200
  max_per_user: 200
  max_invites: 100
  max_audience: organization
  audience_caps:
    organizations: {}
    teams: {team_payments: users}
  calls_per_minute: 60
  public_views_per_minute: 60
  max_concurrent_large_publishes: 4
  max_large_publishes_per_key: 2
```

### Message bounds and memory

An MCP message is bounded at 72 KiB (a REST facade call at 70 KiB), except a call of `artifact_publish`, which may be up to six times `max_content_bytes` plus 72 KiB so that any JSON encoding of the content fits; the content itself is checked against `max_content_bytes` after decoding. A message is read in two steps:

1. Every message is read up to 72 KiB first, before anything else, and counted in its key's limits (RPM, concurrency and the process's MCP slots) like any other.
2. Only then, and only for a key that holds `mcp:artifacts` on an endpoint that serves `artifact_publish`, is a larger message read on, when its first 72 KiB name the call: the method `tools/call` and then `params.name` `artifact_publish`, before the arguments (on the REST facade, `name` before `arguments`). It is read under one of `max_concurrent_large_publishes` slots of the replica, and one key holds at most `max_large_publishes_per_key` of them.
3. Any other message over 72 KiB, padding or the name after the arguments included, is refused with `413` (`400` on the REST facade) after at most 72 KiB and one byte.

So the memory a replica gives to large publishes is bounded: at most `max_concurrent_large_publishes` messages at once, each at most six times `max_content_bytes` plus 72 KiB, held with its decoded arguments while it is handled. With the defaults that is 4 messages of at most 18.07 MiB, at most 2 of them one key's.

A call through the MCP endpoint keeps the REST facade's bound: a message of up to 72 KiB that carries a call of more than 70 KiB, as the client sent it, is refused the same way, with an error that names the 70 KiB bound, unless it publishes a page.

Handling one publish allocates about nine times its message in all, not at once: the message read once, its arguments decoded once and handed to the tool without being encoded and read again (measured on a 3 MiB message: 8.9 times).

| Action | Needs |
| --- | --- |
| Read the settings | `config:read` |
| Read their object counts and the store's ID, which span every organization | `features:manage`, as the objects list |
| Change them | `features:manage`, CSRF and the version read |

A save is audited as `artifacts.set`, a revert as `artifacts.revert`; saving the policy already stored changes nothing.

### Admin API

| Route | What it does | Needs |
| --- | --- | --- |
| `GET /api/v1/admin/artifacts` | the library: `view` `mine`, `shared`, `managed` or `all`, `q`, `limit` | a console sign-in |
| `GET /api/v1/admin/artifacts/{id}` | one page's metadata | a console sign-in that may open it |
| `PUT /api/v1/admin/artifacts/{id}/sharing` | `visibility`, `add_users`, `remove_users`, optional `version` | `artifacts:share` or `artifacts:manage`, CSRF |
| `DELETE /api/v1/admin/artifacts/{id}` | delete a page | `artifacts:publish` (own) or `artifacts:manage`, CSRF |
| `GET /api/v1/admin/artifacts/settings` | the policy, its sources and the storage; with `features:manage`, also the storage's `store` ID and its objects (`pending`, `failed`, `orphaned`, `other_store_pages`) | `config:read` |
| `GET /api/v1/admin/artifacts/objects` | the objects waiting for deletion: `name`, `store`, `size_bytes`, `reason`, `attempts`, `last_error`, `since`, `state` (`pending`, `failed`, `orphaned`), 200 a page with a `cursor` | `features:manage` |
| `DELETE /api/v1/admin/artifacts/objects?name=…` | delete one object of the store configured now at once (`deleted: true`), or forget one a page holds (`forgotten: true`); one already gone answers both `false` | `features:manage`, CSRF |
| `POST /api/v1/admin/artifacts/objects/adopt` | adopt another store's objects once copied (`store`) | `features:manage`, CSRF |
| `PUT /api/v1/admin/artifacts/settings` | replace the policy as a whole (`version`, `artifacts`) | `features:manage`, CSRF |
| `DELETE /api/v1/admin/artifacts/settings` | return to the YAML block (`version`) | `features:manage`, CSRF |
| `GET /artifacts/view/{id}` | the viewer | a console sign-in that may open the page |
| `GET /artifacts/public/{token}` | a public link | none |

## Permissions

| Permission | Built-in roles |
| --- | --- |
| `artifacts:publish` | admin, `team_admin` and `user` (an organization admin too): publish, update and delete one's own pages |
| `artifacts:share` | the same roles: share one's own pages |
| `artifacts:manage` | admin (every page) and organization admin (its organization's pages): list, restrict and delete them |

A team viewer, the global viewer and the operator read what is shared with them and publish nothing. A custom role ceiling of a `user` or `team_admin` can withhold `artifacts:publish` and `artifacts:share`; like every `:manage` permission, `artifacts:manage` is in no custom role.

## Guardrails, limits, records and telemetry

An artifact tool call is a request of its key like any MCP call:

- the server's input guardrails read the arguments before anything is stored, so a guardrail whose models name `mcp:m7gtw` (or that applies to every target) masks or blocks what an agent publishes;
- one count in the key's RPM, a slot of its concurrency and one of the process's MCP operation slots, and `artifacts.calls_per_minute`, counted in the database;
- one row in the [request log](/docs/features/request-events/) (operation `mcp_tools_call`), and one [execution record](/docs/features/mcp-execution-audit/) with server `m7gtw` and server kind `gateway`; neither keeps the content, only its size. With `mcp_request_replay`, the call's [captured record](/docs/features/content-capture/#mcp-operations) keeps the title, the other arguments and the page's size, never the page;
- the audit rows `artifacts.publish`, `artifacts.update`, `artifacts.share` and `artifacts.delete`, with the actor, the request ID and the page's organization, which its organization admin reads in the audit log;
- a span `execute_tool artifact_<name>` under the caller's `traceparent`, and `gateway_mcp_gateway_tool_calls_total{tool,outcome}`.

The viewer counts `gateway_artifact_views_total{access,outcome}` (access `signed_in` or `public`; outcome `served`, `not_found`, `signed_out`, `rate_limited` or `unavailable`) and logs an `artifact_view` line with the request ID, page, user, team and organization, never a client address. With the flag on, `gateway_artifact_pending_objects{state}` counts the objects still to delete (`pending`), those whose deletion failed (`failed`) and those left in a store the gateway no longer configures (`orphaned`, logged as `artifact_object_orphaned` when it happens).

## Errors

| Answer | Meaning |
| --- | --- |
| `initialize` 404, "MCP server unavailable" | the flag is off, the key has no owner or no `mcp:artifacts`, or its user is disabled |
| `isError: true`, `not_found` | no page, or one you may not open or change |
| `isError: true`, `permission_denied` | the user's role lacks the permission the tool needs |
| `isError: true`, `content_too_large` or `invalid_title` | `max_content_bytes` or `max_title_chars` |
| `isError: true`, `artifact_limit` | the user owns `max_per_user` pages |
| `isError: true`, `too_many_invites` or `unknown_user` | `max_invites`, or an invitee who is not a console user of the page's organization |
| `isError: true`, `public_links_disabled` or `audience_over_cap` | `public_links` is off, or the share exceeds a cap |
| `isError: true`, `idempotency_conflict` | the `idempotency_key` was used for other content |
| `isError: true`, `object_store_unavailable` | the object store refused the content; nothing was published |
| JSON-RPC refusal, `rate_limit_exceeded` | `artifacts.calls_per_minute` or the key's RPM |
| HTTP 413 | an MCP message over its bound: 72 KiB, or for `artifact_publish` six times `max_content_bytes` plus 72 KiB; the message names which. A publish over 72 KiB names the method and the tool before its arguments |
| HTTP 503, `artifact_publish_busy` | `max_concurrent_large_publishes` large publishes are being read on this replica, or `max_large_publishes_per_key` of this key's; retry after `Retry-After` |
| HTTP 409, `object_in_other_store` or `object_write_in_flight` | the object to delete is in a store the gateway no longer configures (delete it there, or adopt it), or is a write a publish may still commit (wait five minutes) |
| HTTP 403, `rotation_forbidden` | a key that holds `mcp:artifacts` is rotated, now or on a schedule, by someone other than a global administrator; a key outside the caller's reach answers `404` first |
