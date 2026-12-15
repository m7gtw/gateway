// Every word of the m7gtw.com landing and legal pages, in English:
// the site has no other language (the blog, the docs, the landing and the
// legal pages are English only). The validated design (the full landing
// canvas, version 7) fixed the structure and most of this copy; the open
// decisions (editions, prices, licence, legal entity) are left out of the
// page rather than guessed, and the legal pages say plainly what is not
// stated yet.
//
// Strings that hold markup are trusted, written here, and rendered with
// set:html; nothing a visitor types ever reaches them.

export const DOCS = "/docs/";
export const QUICKSTART = "/docs/start/quickstart/";
export const BENCHMARKS = "/docs/benchmarks/reproduction/";
export const EDITIONS = "/docs/operate/editions/";
export const LEADERBOARD = "https://onthebench.ai/gateways";
export const CONTACT_EMAIL = "contact@m7gtw.com";

/** The date the legal pages were last changed; shown on both. */
export const LEGAL_UPDATED = { text: "5 December 2026", iso: "2026-12-05" };

export const COPY = {
  // Link text on the page is words, never a path (AGENTS.md, public site).
  see: "See",
  meta: {
    title: "m7gtw · the self-hosted AI gateway",
    description:
      "m7gtw is a self-hosted AI gateway in Go: one OpenAI-compatible API for every provider, with routing, budgets, guardrails, costed traces and evaluations on your own infrastructure.",
    termsTitle: "Terms of Service · m7gtw",
    termsDescription: "The terms for using the m7gtw.com website, its documentation, the m7 ai assistant and the contact form.",
    privacyTitle: "Privacy · m7gtw",
    privacyDescription: "What the m7gtw.com website collects: cookie-free first-party analytics, the contact form, and the m7 ai assistant.",
    ogAlt: "m7gtw, the self-hosted AI gateway",
  },
  nav: {
    features: "Features",
    performance: "Performance",
    docs: "Docs",
    editions: "Editions",
    contact: "Contact",
    blog: "Blog",
    start: "Get started",
    theme: "Switch between dark and light theme",
    motion: "Pause or play background motion",
    menu: "Menu",
    main: "Main",
    skip: "Skip to content",
  },
  hero: {
    eyebrow: "Self-hosted AI gateway",
    // Sets expectations while the console, defaults and APIs still change
    // between releases; removed when the API is declared stable.
    notice: "In active development: the console, defaults and APIs still change between releases.",
    noticeLink: "Change log",
    title: "All your AI traffic, in plain sight.",
    lead: "One OpenAI-compatible API for every provider: routing, budgets, guardrails and costed traces, on your own infrastructure.",
    primary: "Run the quickstart",
    secondary: "See the benchmark",
    tour: "Watch the tour",
    // The request path, the README's diagram: its words, and one
    // accessible name for the whole drawing.
    path: {
      entryHead: "ONE ENTRY",
      coreHead: "ONE GO BINARY",
      destHead: "DESTINATIONS",
      apps: ["Your apps", "and agents"],
      capabilities: ["Routing and fallback", "Cost and budgets", "Guardrails", "Evals built-in", "Multi-tenant", "Console", "Analytics", "Catalog", "API", "and more…"],
      destinations: ["AI models", "MCP", "Agents", "IDEs", "Bots", "and more…"],
      obs: "Observability",
      otel: "OpenTelemetry",
      signals: "metrics · logs · traces · replay · end-to-end",
      label:
        "Request path: your apps and agents call m7gtw, one Go binary with routing and fallback, cost and budgets, guardrails, built-in evals, multi-tenancy, the console, analytics, the catalog, the API and more. m7gtw sends each request on to AI models, MCP, agents, IDEs, bots and more, with observability over OpenTelemetry across the whole path: metrics, logs, traces, replay and end-to-end request journeys.",
    },
  },
  stats: {
    p99: "p99 latency added per request",
    rps: "requests per second on four cores, no failures",
    mem: "memory under load",
    cells: "client-to-provider format pairs measured",
  },
  console: {
    label: "Console",
    eyebrow: "Console",
    title: "Every request, priced and traced.",
    tabs: ["Request logs", "Costs by team", "Routing"],
    logsTitle: "Request logs",
    logsSub: "Last 24 hours · illustrative data",
    logsNote:
      "Row 3: the provider answered 429 and the fallback served it. Row 6: the key's policy does not allow that model, so nothing left the building.",
    costsTitle: "Costs by team",
    costsSub: "November · budget in USD · illustrative data",
    costsNote:
      "Every call is priced when it happens. A team that reaches its budget is stopped before the provider is called, not on next month's invoice.",
    routeTitle: "Routing · chat-default",
    routeSub: "Alias seen by apps · illustrative data",
    routeNote:
      "Apps keep calling one alias. Weights, canaries, latency or cost rules and the fallback order change in the console, with no deploy.",
  },
  dropin: {
    eyebrow: "Drop-in",
    title: "One SDK, any model.",
    lead: "Point any OpenAI-compatible client at the m7 gateway. Each model name is an alias your operator defines, running on the main providers worldwide.",
    yourGateway: "# your gateway",
    gatewayKey: "# a gateway key, never a provider's",
    aliases: ["# Aliases your operator defines;", "# each can run on a different provider."],
    copy: "Copy",
    copied: "Copied",
  },
  journey: {
    eyebrow: "How it works",
    title: "From the first provider to production.",
    lead: "Every step runs inside m7gtw, on the same traffic, ledger and permissions.",
    start: "Start",
    end: "In production",
    all: "See all features",
    more: "And more…",
    compared: "Compared:",
    steps: [
      ["Connect providers", "134 presets, OpenAI, Anthropic, Gemini, Vertex AI, Bedrock, Azure, Mistral, Groq, Cohere and Maritaca AI among them. Provider keys stay in the gateway.", "/docs/features/feature-providers/"],
      ["One endpoint for your apps", "Apps call one alias with the OpenAI SDK, or keep Anthropic, Responses or Gemini code. Four client dialects reach six provider dialects.", "/docs/features/protocol-translation/"],
      ["Route and fall back", "Weights, sticky canaries, latency and health-aware ordering, retries and circuit breakers, plus exact and semantic cache, changed without a deploy.", "/docs/features/feature-routing/"],
      ["Budgets and limits", "Budgets and token limits per team, key and end user are checked before any provider call. Spend stops at the limit, not at the invoice.", "/docs/features/budgets-and-tpm/"],
      ["Guardrails and privacy", "Mask personal data, block requests, enforce a system prompt. Logs and spans hold metadata only; prompts are kept only under a policy you enable.", "/docs/features/feature-guardrails/"],
      ["Traces and logs", "Each request is a tree of timed, costed spans in the gateway's own PostgreSQL. Coding-agent runs are grouped from the traffic itself.", "/docs/features/traces/"],
      ["Evaluate quality", "Datasets, experiments and judges on real traffic. Judge calls are routed, budgeted, priced and linked both ways to what they judged.", "/docs/features/feature-evals/"],
      ["Analytics and cost", "An automatic price book prices every provider attempt, retries and fallbacks included, by team, key and model. Metrics and alerts export over OTLP.", "/docs/features/usage-valuation/"],
      ["Teams and organizations", "Organizations cap the models their teams may use; custom roles, SSO with OIDC, SCIM and an audit trail.", "/docs/features/organizations/"],
      ["MCP and agents", "MCP servers, A2A agents and AG-UI agents behind the same keys as models: only approved tools per team, stored credentials, every call audited and traced.", "/docs/features/feature-mcp-agents/"],
    ] as [string, string, string, string?][],
  },
  video: {
    eyebrow: "Tour",
    title: "The console at work.",
    note: "Recorded from the real console.",
    close: "Close the video",
  },
  perf: {
    // The method link alone: the details live on the method page.
    method: "See the bench method",
    see: "See the full benchmark against other gateways",
  },
  quick: {
    eyebrow: "Quickstart",
    title: "Running in about ten minutes.",
    lead: "Docker Compose starts the gateway and PostgreSQL on your machine. Telemetry goes to your own collector, when you turn it on.",
    steps: [
      ["Start it", "Clone the repository, write the local secrets with your OpenAI key in OPENAI_API_KEY, and start the published image with PostgreSQL; the first start runs the migrations.", "/docs/start/quickstart/"],
      ["Send the first request", "chat-default routes to an OpenAI model in the example configuration.", ""],
      ["Open the console", "One command copies the admin token to your clipboard, never printing it, and opens the console. Find the call in Logs → Requests, then create an app key.", "/docs/features/console/#first-sign-in"],
    ] as [string, string, string][],
    also: "Also runs as a single binary, with npx, or on Kubernetes (Helm or Kustomize).",
    tfTitle: "Local Kubernetes with Terraform",
    tfText: "One folder and terraform apply on minikube, k3s, k3d or kind: the gateway, PostgreSQL and the console, tokens generated for you.",
    tfLink: "Install with Terraform",
    hostedLink: "Or deploy it on Render, DigitalOcean or a cloud",
  },
  docsSec: {
    eyebrow: "Documentation",
    title: "Start from the docs.",
    cards: [
      ["Concepts", "How it works", "What happens to a request, stage by stage.", "/docs/start/how-it-works/"],
      ["Guide", "Deploy and operate", "Compose, a native binary or Kubernetes, and what you supply.", "/docs/operate/deployment-modes/"],
    ] as [string, string, string, string][],
    agents: `For agents and LLMs: <a class="c-link" href="/llms.txt">llms.txt</a> indexes the site and the docs, <a class="c-link" href="/docs/llms-full.txt">llms-full.txt</a> holds the docs in one file, and every page has a .md twin.`,
  },
  ask: {
    eyebrow: "m7 ai",
    title: "Talk to your gateway, right in the console.",
    lead: "In the console, m7 ai answers questions about your usage, costs and logs from your gateway's own data, and shows only what you are allowed to see.",
    panelSub: "Only about m7gtw, only from the docs",
    exampleQ: "What happens when a team reaches its budget?",
    exampleA:
      "The gateway refuses the request before calling the provider, so nothing more is spent. The refusal appears in the request log with the team and the key.",
    exampleQ2: "Can you write a poem about my cat?",
    exampleA2: "I only answer questions about m7gtw. Try routing, keys, budgets or the console.",
    example: "Example",
    question: "Question",
    placeholder: "Ask about routing, keys, costs…",
    send: "Send question",
    close: "Close",
    fine: "Do not type personal data. Questions are not stored; a refused one is logged only as a hash.",
    intro: "Ask about routing, keys, budgets or the console. Answers come from the docs.",
    thinking: "Looking it up…",
    sources: "See:",
    exampleSrc: "Budgets and TPM",
    // The section is about the console's m7 ai; the floating button speaks
    // for the site's own m7 ai.
    more: `<a class="c-link" href="/docs/features/ask-ai/">See m7 ai in the console</a>`,
    errors: {
      refused: "I only answer questions about m7gtw, in plain words. Try routing, keys, budgets or the console.",
      limited: "That is a lot of questions in a short time. Try again in a little while.",
      tomorrow: "m7 ai has used today's free allowance and is back tomorrow. The docs have the answers meanwhile.",
      challenge: "The bot check did not pass. Reload the page and try again.",
      error: "Something went wrong on our side. The docs have the answers meanwhile.",
      long: "Keep the question under 300 characters.",
    },
  },
  editions: {
    eyebrow: "Editions",
    title: "One core, two editions.",
    lead: "Both editions are the same binary. Enterprise turns on with a signed licence key, checked locally with no network call.",
    coreMeta: "Community",
    core: "The gateway and its console, free to run on your own infrastructure. Open source under the Apache License 2.0.",
    entMeta: "Enterprise",
    ent: "The same binary, with features such as single sign-on, SCIM, organizations and evaluations turned on by a licence key. Try it free for 14 days; production use needs a subscription.",
    entCta: "Write to us",
    compare: "Compare the editions",
    terms: "Prices are set per order and are not published. Write to us for a quote.",
  },
  faq: {
    eyebrow: "FAQ",
    title: "Questions people ask first.",
    items: [
      ["What is m7gtw?", "A self-hosted AI gateway in Go: one OpenAI-compatible API with routing, budgets, guardrails, traces and evaluations, for teams with roles and permissions."],
      ["Where does it run, and where does my data go?", "On your infrastructure, next to your PostgreSQL. Requests go from your apps to the gateway to your providers, never through our servers."],
      ["Do I have to change my code?", "Only the base URL and the key. Use the OpenAI SDK for every model; existing Anthropic, Responses or Gemini code works too."],
      ["Which providers and models does it support?", "134 provider presets, from OpenAI, Anthropic, Gemini, Vertex AI, Bedrock and Azure to Mistral, Groq, Cohere and any OpenAI-compatible endpoint. Apps speak one of four client dialects and the gateway translates to six provider dialects."],
      ["How do I deploy it?", "With Docker Compose, as a single binary, with npx, or on Kubernetes with Helm or Kustomize; a Terraform folder sets it up on a local minikube, k3s, k3d or kind cluster. It stores its data in your PostgreSQL."],
      ["How do I configure and operate it?", "Three ways over the same settings: config.yaml for versioned, GitOps-style setup; the web console at /ui/ for day-to-day work; and the versioned admin API (/api/v1/admin), described in OpenAPI, for automation."],
      ["Can I turn features on and off?", "Yes. Every feature sits behind one of 463 feature flags, each with a documented default, so you run only what you need. Flags live in config.yaml, and many of them can also change at runtime from the console or the admin API."],
      ["Which licence does it use?", "Community, the free edition, is open source under the Apache License 2.0. Enterprise is the same binary under the m7gtw Enterprise License, turned on with a signed key checked offline; a 14-day trial key is supported."],
    ] as [string, string][],
    m7: ["Prefer to ask in your own words what the gateway can do? Click", "in the bottom-right corner."],
  },
  contact: {
    eyebrow: "Contact",
    title: "Tell us what you are routing.",
    lead: "Editions, deployments or the benchmark: we answer by e-mail.",
    copyMail: "Copy address",
    copied: "Copied",
    name: "Name",
    email: "E-mail",
    message: "Message",
    honeypot: "Leave this field empty",
    optin: "Link this visit to my message in the site's analytics (optional).",
    optinSmall: "An opaque contact ID, never your e-mail. Unticked, the visit stays anonymous.",
    challenge: "Bot check (Cloudflare Turnstile). It loads when you start typing.",
    send: "Send message",
    keeps: "What the form keeps:",
    privacy: "Privacy",
    sending: "Sending…",
    sent: "Thank you. Your message is stored and we will answer by e-mail.",
    errors: {
      invalid: "Check the fields: a name, a valid e-mail and a message of at least 10 characters.",
      challenge: "The bot check did not pass. Wait for it to finish, or reload the page.",
      limited: "Too many messages from this connection. Try again later, or write to contact@m7gtw.com.",
      error: "The message could not be sent. Write to contact@m7gtw.com instead.",
    },
  },
  footer: {
    terms: "Terms of Service",
    privacy: "Privacy",
    choices: "Privacy choices",
    pause: "Pause animations",
    play: "Play animations",
    rights: "© 2026 m7gtw",
  },
  legal: {
    eyebrow: "Legal",
    updated: "Last updated",
  },
  // The blog: its index, filter, post page and feeds.
  blog: {
    name: "Blog",
    title: "Blog · m7gtw",
    description: "Engineering notes and release stories from m7gtw, the self-hosted AI gateway: how it is built, measured and shipped.",
    heading: "Notes from building m7gtw",
    lead: "Engineering write-ups and release stories, written from the repository. Every claim comes with the commands to reproduce it.",
    filter: "Filter",
    filterLabel: "Filter posts",
    all: "All posts",
    category: "Category",
    tag: "Tag",
    author: "Author",
    related: "Related posts",
    tabs: "Tabs",
    diagramOpen: "Open the diagram full size",
    video: "Video",
    clear: "Show all posts",
    count: (n: number) => (n === 1 ? "1 post" : `${n} posts`),
    empty: "No post matches this filter yet.",
    pageTitle: (n: number) => `Page ${n}`,
    newer: "Newer posts",
    older: "Older posts",
    pages: "Pages",
    open: "Read the post",
    breadcrumb: "Breadcrumb",
    published: "Published",
    updated: "Updated",
    by: "By",
    minutes: (n: number) => `${n} min read`,
    toc: "On this page",
    docs: "Read in the docs",
    previous: "Previous post",
    next: "Next post",
    quickstart: "Try m7gtw on your machine in a few minutes.",
    quickstartLink: "Run the quickstart",
    markdown: "View as Markdown",
    rss: "RSS feed",
    releasesFeed: "Releases feed",
    tags: "Tags",
    copy: "Copy",
    copied: "Copied",
    code: "Code",
    table: "Table",
    draft: "Draft",
    reproduce: "Reproduce it",
    note: "Note",
    tip: "Tip",
    caution: "Caution",
    danger: "Danger",
    categories: { article: "Article", release: "Release" },
    feedTitle: "m7gtw blog",
    releasesTitle: "m7gtw releases",
  },
};

/** The address of a landing or legal page. */
export const pagePath = (page: "home" | "terms" | "privacy") => (page === "home" ? "/" : `/${page}/`);

/** The blog index. */
export const BLOG_PATH = "/blog/";
