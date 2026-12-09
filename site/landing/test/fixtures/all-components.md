Every component of the blog's Markdown, used once, for the build tests. This
file lives under test/fixtures/ and is never part of the content collection,
so it never ships.

## Callouts and code

:::note[A titled note]
Text with **bold** and `code`.
:::

:::reproduce
```sh
npm --prefix site/landing test
```
:::

## Tabs

::::tabs
:::tab[First]
The first panel.

```sh
echo one
```
:::
:::tab[Second]
The second panel.
:::
::::

## Media

::video[A short fixture clip]{src="/blog/fixture/demo.webm" poster="/blog/fixture/poster.webp" width="320" height="180"}

::diagram[Input flows to output]{src="/blog/fixture/diagram.svg" caption="A fixture diagram."}

## Links

::link{href="/docs/reference/variables/"}

::link{href="/blog/reindexing-only-what-changed/"}
