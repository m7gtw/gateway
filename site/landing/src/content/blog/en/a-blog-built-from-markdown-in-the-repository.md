---
title: "A blog built from Markdown in the repository"
description: "The m7gtw blog is Markdown files in the repository, checked by the build: strict front matter, drafts that never ship, feeds and a Markdown twin per post."
date: 2026-12-04
author: team
category: article
tags: [docs, frontend, deploy]
docs:
  - title: Overview
    href: /docs/start/overview/
  - title: Quickstart
    href: /docs/start/quickstart/
draft: false
---


The m7gtw blog lives at `m7gtw.com/blog/`. Every post is a Markdown file in the repository, built into static pages together with the landing page. There is no editor and no publishing server: a pull request is the editor, and review and history come from Git.

## Write a post

A script scaffolds the file. The title becomes the slug and the address.

```sh
npm --prefix site/landing run new-post -- "Reindexing only what changed"
```

The new file starts as `draft: true`. A draft never ships: the production build leaves it out, and the site check fails if a draft's slug appears anywhere in the build.

The front matter is strict. A key the schema does not know fails the build, so a typo never drops a field silently. Tags come from a closed list, and a post that names a release must name a version that exists in the changelog.

## What a reader gets

- An index of cards, newest first, with a filter of categories and tags as one select. It also works without JavaScript.
- Posts with a breadcrumb, a table of contents, code with a Copy button, "Reproduce it" callouts, a "Read in the docs" list, and up to three related posts.
- Feeds at `/blog/rss.xml`, `/blog/atom.xml` and `/blog/releases/rss.xml`.
- A Markdown twin of every post, at the post's address with `.md`, for agents. The posts are in the sitemap and in `llms.txt`.

## What a post may contain

Plain Markdown with tables, plus a few named components: callouts, tabs, link cards, pre-rendered SVG diagrams and self-hosted video. Raw HTML fails the build, and so does an SVG that carries a script, a stylesheet or an outside reference. Video loads nothing until played and there are no third-party embeds, so the site's Content Security Policy stays closed.

A link card reads its title and summary from the target docs page or post at build time. A target that does not exist fails the build.

## One language

The blog is written in English, at `/blog/`, like the rest of the site and the docs. Each post has one file and one address.

The blog has no feature flag: it is part of the site, not of the gateway. Its pages are measured on the same slow-phone profile as the docs.
