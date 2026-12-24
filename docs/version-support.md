# Version support

Which m7gtw versions receive fixes, and how a fix reaches you.

[Editions and licences](editions.md) · [Upgrade test N-1/N](upgrade-n1-n.md) · [Support](support.md)

## The policy today

- **Only the latest version receives fixes.** A fix ships in the next version; upgrade to get it. Versions are cut from `main`.
- **Security fixes ship to both editions at the same time.** There is one image and one version number for Community and Enterprise; an Enterprise licence unlocks features, never a different build.
- **Upgrades are tested.** The [N-1/N upgrade test](upgrade-n1-n.md) checks compatibility while the previous version and the new one share a database during a rolling upgrade.

There is no long-term support line today.

The current delivery workflow publishes from `main`. A separately maintained line would need its own CI and delivery path. [Publishing a release](ci.md#publishing-a-release)
