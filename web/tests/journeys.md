# Critical journeys

The journeys every pull request proves against the real gateway (binary, PostgreSQL, a fake upstream): `scripts/ci/e2e-stack.sh` runs `web/tests/e2e/journeys.spec.mjs`. Each journey has exactly one owning test; a change to a journey edits that test instead of adding another. A new journey replaces one or fits the end-to-end job's 4-minute budget.

| #   | Journey                                                         | Contract it protects                                                                  | Owning test                                               |
| --- | --------------------------------------------------------------- | ------------------------------------------------------------------------------------- | --------------------------------------------------------- |
| 1   | Sign in with the admin token                                    | the console session opens and the navigation loads                                    | `1. Sign in with the admin token`                         |
| 2   | Empty start: add a provider, discover a model, enable its alias | a gateway with an empty catalog reaches its first enabled alias from the console      | `2. Discover and enable an alias from an empty start`     |
| 3   | Create a team and its access policy                             | the team's model and route grants persist                                             | `3. Persist the team's exact model and route grants`      |
| 4   | Issue a virtual key for the team                                | the one-time secret is shown once and the key is listed                               | `4. Issue and capture the team's one-time key`            |
| 5   | Call the API with the key                                       | inference answers 200 with a known cost (`gateway_cost_usd`) and a request ID         | `5. Serve and value a real chat request`                  |
| 6   | Find the request in Logs                                        | the request is listed with its team, status and cost; the drawer shows its request ID | `6. Show the team's cost and correlation ID in Logs`      |
| 7   | Send from the Playground as the team                            | the session sends as the team and links to its log                                    | `7. Send as the team in Playground and find its log link` |
| 8   | Disable the alias                                               | the next call is refused (4xx) and the refusal is recorded                            | `8. Disable the alias and find the recorded refusal`      |
