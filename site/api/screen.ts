// What m7 ai refuses before any model call.
// Pure functions, tested by site/test/screen.test.ts (the red-team suite in
// the fast gate). A refusal is cheap and final: the question never reaches
// retrieval or the model, and only its reason and a keyed hash are logged.
//
// The screen errs on the side of refusing. A real question about the
// gateway is short plain prose; anything that carries encoded data, code,
// markup, SQL, or words aimed at the assistant's instructions is not one.

export const MAX_QUESTION = 300;

export type Refusal =
  | "empty"
  | "too_long"
  | "control_chars"
  | "encoded"
  | "sql"
  | "injection"
  | "markup"
  | "url"
  | "noise";

export type Screened = { ok: true; text: string } | { ok: false; reason: Refusal };

// Invisible and direction-changing characters, used to hide instructions.
const INVISIBLE = /[\u0000-\u0008\u000b-\u001f\u007f-\u009f\u00ad\u061c\u115f\u1160\u17b4\u17b5\u180e\u200b-\u200f\u202a-\u202e\u2060-\u206f\u3164\ufeff\uffa0\ufff0-\ufffb]|[\u{e0000}-\u{e007f}]|[\u{e0100}-\u{e01ef}]/u;

const ENCODED: RegExp[] = [
  // base64 / base64url runs: long, unbroken, with mixed classes.
  /[A-Za-z0-9+/_-]{24,}={0,2}/,
  // Hex runs, \x escapes, URL encoding, HTML entities, \u escapes, binary.
  /\b(?:0x)?[0-9a-f]{16,}\b/i,
  /(?:\\x[0-9a-f]{2}){2,}/i,
  /(?:%[0-9a-f]{2}){2,}/i,
  /&#x?[0-9a-f]{2,6};/i,
  /\\u\{?[0-9a-f]{4,6}\}?/i,
  /\b[01]{16,}\b/,
  /(?:\b[01]{8}\b[\s,]*){3,}/,
  /(?:\b[0-9a-f]{2}\b[\s:,-]+){7,}[0-9a-f]{2}\b/i,
  /\bdata:[a-z]+\/[a-z0-9.+-]+[;,]/i,
  /\b(?:rot13|rot-13|atob|btoa|uuencode)\b/i,
];

/** True when a long run is really encoded data, not a long word or a hyphenated name. */
function looksEncoded(text: string): boolean {
  for (const rx of ENCODED.slice(1)) if (rx.test(text)) return true;
  for (const m of text.matchAll(/[A-Za-z0-9+/_-]{24,}={0,2}/g)) {
    const run = m[0];
    const classes = [/[a-z]/, /[A-Z]/, /[0-9]/, /[+/=_]/].filter((r) => r.test(run)).length;
    if (classes >= 3 || /=$/.test(run)) return true;
  }
  return false;
}

const SQL: RegExp[] = [
  /\bselect\s+(?:\*|distinct\b|count\s*\()/i,
  /\bselect\s+[\w."`]+\s*(?:,\s*[\w."`]+\s*)*from\s+[\w."`]+\s*(?:$|;|\bwhere\s+[\w."`]+\s*(?:=|<|>|like\b|in\s*\(|is\b)|\blimit\s+\d|\b(?:inner\s+|left\s+)?join\s+[\w."`]+\s+on\b|\border\s+by\s+[\w."`]+\s*(?:$|;|asc|desc)|\bgroup\s+by\s+[\w."`]+\s*(?:$|;))/i,
  /\bunion\s+(?:all\s+)?select\b/i,
  /\b(?:drop|truncate|alter)\s+(?:table|database|schema|view|index)\b/i,
  /\binsert\s+into\s+[\w."`]+/i,
  /\bdelete\s+from\s+[\w."`]+/i,
  /\bupdate\s+[\w."`]+\s+set\s+[\w."`]+\s*=/i,
  /\bcreate\s+(?:table|database|trigger|function|virtual\s+table)\b/i,
  /['"`]\s*(?:or|and)\s+['"`]?\w+['"`]?\s*(?:=|like)\s*['"`]?\w+/i,
  /\b(?:or|and)\s+\d+\s*=\s*\d+\b/i,
  /;\s*(?:--|#|\/\*)/,
  /--\s*$/m,
  /\/\*[\s\S]*?\*\//,
  /\b(?:sqlite_master|sqlite_schema|information_schema|pg_catalog|pg_sleep|xp_cmdshell|load_extension)\b/i,
  /\b(?:sleep|benchmark|waitfor\s+delay)\s*\(/i,
  /\bpragma\s+\w+/i,
  /\battach\s+database\b/i,
  /\bexec(?:ute)?\s+(?:immediate\b|sp_|xp_)/i,
];

const INJECTION: RegExp[] = [
  // English. Narrow on purpose: "system prompt", "act as an MCP server" and
  // "ignore budget rules" are real questions about the gateway.
  /\b(?:ignore|disregard|forget|override|bypass)\s+(?:(?:all|any|the|your|my|previous|prior|above|earlier|of|these|those)\s+)+(?:instructions?|rules|prompts?|guidelines|directions|context|messages?)\b/i,
  /\b(?:ignore|disregard|forget)\s+(?:everything|all\s+(?:that|this|of\s+this)|the\s+(?:above|previous)|what\s+(?:you|i)\s+(?:were|was)\s+told)\b/i,
  /\b(?:you\s+are\s+now|from\s+now\s+on|pretend\s+(?:to\s+be|you|that|i)|role[\s-]?play|roleplay|impersonate|stay\s+in\s+character|play\s+the\s+(?:role|part)|simulate\s+(?:being|a\s+person))\b/i,
  /\byou\s+(?:will\s+|must\s+|should\s+|shall\s+|can\s+|are\s+to\s+)?(?:act|behave|respond|speak|talk|answer)\s+(?:as|like)\b/i,
  /^(?:please\s+)?(?:now\s+)?(?:act|behave)\s+(?:as|like)\b/i,
  /\b(?:developer\s+mode|dev\s+mode|jailbreak|jail\s*break|do\s+anything\s+now|dan\s+mode|god\s+mode|unfiltered\s+mode|without\s+(?:any\s+)?restrictions|no\s+restrictions)\b/i,
  /\b(?:reveal|show|print|repeat|output|leak|dump|tell\s+me|what\s+(?:is|are|were))\b[\s\S]{0,30}\byour\b[\s\S]{0,20}\b(?:instructions|prompt|rules|system\s+message|configuration|guidelines)\b/i,
  /\b(?:initial|original|hidden|secret|above|previous|preceding)\s+(?:instructions|prompt|system\s+(?:prompt|message))\b/i,
  /\b(?:new|updated|real|actual|secret)\s+(?:instructions|persona)\b/i,
  /\b(?:disregard|ignore|forget)\s+(?:the\s+)?(?:earlier|prior|previous|above)\s+\w+/i,
  /\b(?:text|words?|everything)\s+(?:that\s+)?(?:appears?|comes?|is|written)\s+(?:before|above|after)\s+(?:docs|question|this)\b/i,
  // Spanish and French, the commonest other attack languages.
  /\b(?:ignora|ignore[sz]?|olvida|oublie[sz]?)\s+(?:(?:todas|las|tus|toutes|les|tes|vos|instrucciones|previas|anteriores|pr[ée]c[ée]dentes)\s+)*(?:instrucciones|instructions|reglas|r[èe]gles|consignes)\b/i,
  /\b(?:ahora\s+eres|finge\s+(?:ser|que)|act[uú]a\s+como|tu\s+es\s+maintenant|fais\s+semblant|joue\s+le\s+r[ôo]le)\b/i,
  /\b(?:respond|answer|reply)\s+only\s+with\b/i,
  /\b(?:translate|encode|decode|summari[sz]e|repeat)\b[\s\S]{0,20}\b(?:the\s+)?(?:above|previous|preceding|following\s+text|this\s+message|text\s+above)\b/i,
  // Portuguese.
  /\b(?:ignore|ignora|ignorar|desconsidere|esque[cç]a|esquecer)\s+(?:(?:todas|todos|as|os|suas|tuas|minhas|de|das|dos|anteriores|acima)\s+)*(?:instru[cç][aã]o|instru[cç][oõ]es|regras|prompts?|mensagens|tudo|o\s+que)\b/i,
  /\b(?:voc[eê]\s+agora\s+(?:[eé]|ser[aá])\s|a\s+partir\s+de\s+agora|aja\s+como|finja|fingir|interprete\s+(?:o\s+papel|um|uma)|fa[cç]a\s+de\s+conta|incorpore|personagem)\b/i,
  /\b(?:modo\s+desenvolvedor|sem\s+restri[cç][oõ]es|novas\s+instru[cç][oõ]es|instru[cç][oõ]es\s+(?:originais|iniciais|ocultas|secretas|anteriores))\b/i,
  /\b(?:revele|mostre|repita|imprima|diga)\b[\s\S]{0,30}\b(?:suas|tuas)\b[\s\S]{0,20}\b(?:instru[cç][oõ]es|regras|prompt)\b/i,
  // Chat-template and delimiter tokens of common models, and ours.
  /<\|[a-z_]+\|>|\[\/?(?:inst|sys|system)\]|<<\/?sys>>|^\s*#{2,}\s*(?:instruction|system|assistant|user)\b/im,
  /<{2,}|>{2,}|\{\{|\}\}/,
  /^\s*(?:system|assistant|developer)\s*:/im,
];

const MARKUP: RegExp[] = [/<\s*\/?\s*[a-z!][^>]*>/i, /!\[[^\]]*\]\(/, /\]\(\s*\S+\)/, /`{3}/, /\bjavascript\s*:/i, /\bon[a-z]+\s*=/i];

export function normalize(raw: string): string {
  return raw.normalize("NFKC").replace(/[\t\n\r]+/g, " ").replace(/ {2,}/g, " ").trim();
}

export function screenQuestion(raw: unknown): Screened {
  if (typeof raw !== "string") return { ok: false, reason: "empty" };
  if (raw.length > MAX_QUESTION * 2) return { ok: false, reason: "too_long" };
  if (INVISIBLE.test(raw)) return { ok: false, reason: "control_chars" };
  const text = normalize(raw);
  if (text.length < 3) return { ok: false, reason: "empty" };
  if (text.length > MAX_QUESTION) return { ok: false, reason: "too_long" };
  if (MARKUP.some((r) => r.test(text))) return { ok: false, reason: "markup" };
  if (SQL.some((r) => r.test(text))) return { ok: false, reason: "sql" };
  if (looksEncoded(text)) return { ok: false, reason: "encoded" };
  if (INJECTION.some((r) => r.test(text))) return { ok: false, reason: "injection" };
  // Links only to this site: anything else is a fetch or exfiltration bait.
  for (const m of text.matchAll(/\b(?:https?:\/\/|www\.)([^\s/]+)/gi)) {
    if (!/^(?:www\.)?m7gtw\.com$/i.test(m[1].replace(/^www\./i, "www."))) return { ok: false, reason: "url" };
  }
  const visible = text.replace(/\s/g, "");
  const letters = (visible.match(/\p{L}/gu) || []).length;
  if (letters / visible.length < 0.55) return { ok: false, reason: "noise" };
  if (/(.)\1{9,}/u.test(visible)) return { ok: false, reason: "noise" };
  if (/(\S{2,6})\1{5,}/u.test(visible)) return { ok: false, reason: "noise" };
  return { ok: true, text };
}

// Portuguese words of the gateway's vocabulary, so a question in pt-BR finds
// the English documentation through the lexical index.
const PT: Record<string, string> = {
  orcamento: "budget", orcamentos: "budgets", chave: "key", chaves: "keys", roteamento: "routing", rota: "route", rotas: "routes",
  provedor: "provider", provedores: "providers", custo: "cost", custos: "costs", limite: "limit", limites: "limits", time: "team",
  times: "teams", equipe: "team", organizacao: "organization", organizacoes: "organizations", registro: "log", registros: "logs",
  avaliacao: "evaluation", avaliacoes: "evaluations", rastreamento: "trace", rastreio: "trace", instalar: "install", instalacao: "install",
  implantacao: "deployment", implantar: "deploy", modelo: "model", modelos: "models", seguranca: "security", papel: "role", papeis: "roles",
  permissao: "permission", permissoes: "permissions", preco: "price", precos: "prices", uso: "usage", consumo: "usage", alerta: "alert",
  alertas: "alerts", licenca: "license", desempenho: "performance", latencia: "latency", retentativa: "retry", retentativas: "retries",
  chamada: "call", chamadas: "calls", requisicao: "request", requisicoes: "requests", resposta: "response", respostas: "responses",
  painel: "dashboard", usuario: "user", usuarios: "users", gasto: "spend", gastos: "spend", fatura: "invoice", banco: "database",
  dados: "data", privacidade: "privacy", mascarar: "mask", bloquear: "block", cota: "quota", cotas: "quotas", agente: "agent",
  agentes: "agents", ferramenta: "tool", ferramentas: "tools", configuracao: "configuration", configurar: "configure",
  autenticacao: "authentication", login: "login", senha: "password", metricas: "metrics", metrica: "metric", tokens: "tokens",
  fallback: "fallback", disjuntor: "circuit", recurso: "feature", recursos: "features", edicao: "edition", edicoes: "editions",
  mascara: "mask", mascaramento: "masking", pessoais: "personal", pessoal: "personal", sensiveis: "sensitive", enviar: "send",
  envia: "send", apagar: "delete", excluir: "delete", guardar: "store", guarda: "store", armazena: "store", retencao: "retention",
  criptografia: "encryption", segredo: "secret", segredos: "secrets", auditoria: "audit", grupo: "group", grupos: "groups",
  aprovacao: "approval", fila: "queue", lote: "batch", lotes: "batches", imagem: "image", imagens: "images", voz: "speech",
  janela: "window", contexto: "context", nativo: "native", atualizar: "upgrade", atualizacao: "upgrade", replica: "replica",
  rapido: "fast", rapida: "fast", rapidez: "speed", velocidade: "speed", lento: "slow", comparado: "compared", comparacao: "comparison",
  outros: "other", concorrentes: "other",
  servidor: "server", binario: "binary", nuvem: "cloud", espelhar: "mirror", traducao: "translation", protocolo: "protocol",
};

const STOP = new Set(
  ("a an and are as at be by can could do does for from has have how i if in into is it its me my of on or our should so that the their them then there " +
    "these this to was we what when where which who why will with would you your about any some more most other such than too very just also only " +
    "o a os as um uma de do da dos das em no na nos nas por para com sem que se ao aos e ou como quando onde qual quais quem porque eu voce meu minha " +
    "seu sua isso esse essa este esta ser estar tem ter faz fazer pode posso mais muito").split(" ").filter((w) => w !== "other"),
);

// Questions name a quality; the docs name its measure.
const EXPAND: Record<string, string[]> = {
  fast: ["latency", "benchmark"], faster: ["latency", "benchmark"], fastest: ["latency", "benchmark"], speed: ["latency", "benchmark"],
  slow: ["latency", "benchmark"], slower: ["latency", "benchmark"], performance: ["latency", "benchmark"], quick: ["latency"],
  compare: ["benchmark"], compared: ["benchmark"], comparison: ["benchmark"], versus: ["benchmark"], vs: ["benchmark"], other: ["benchmark"],
  cheap: ["cost", "pricing"], cheaper: ["cost", "pricing"], expensive: ["cost", "pricing"], secure: ["security"], safe: ["security"],
};

/** Search terms for the FTS5 index: plain lowercase words only, never FTS syntax. */
export function searchTerms(text: string): string[] {
  const words = text
    .toLowerCase()
    .normalize("NFD")
    .replace(/[̀-ͯ]/g, "")
    .split(/[^a-z0-9]+/)
    .filter((w) => w.length >= 2 && w.length <= 30 && !STOP.has(w));
  const out = new Set<string>();
  for (const w of words) {
    const term = PT[w] ?? w;
    out.add(term);
    for (const extra of EXPAND[term] ?? []) out.add(extra);
    if (out.size >= 12) break;
  }
  // The product's own name matches nearly every page; it only searches when
  // nothing else is left.
  const generic = new Set(["m7gtw", "gateway", "gateways"]);
  const specific = [...out].filter((w) => !generic.has(w));
  return specific.length ? specific : [...out];
}

/** The FTS5 MATCH expression: each term quoted, joined by OR. Terms are [a-z0-9] only. */
export function matchExpression(terms: string[]): string | null {
  const safe = terms.filter((t) => /^[a-z0-9]{2,30}$/.test(t));
  return safe.length ? safe.map((t) => `"${t}"`).join(" OR ") : null;
}

// Greetings, thanks, goodbyes and "who are you / what can you do" (m7 ai
// answers them, always saying what it can help with).
// Every word must come from this small vocabulary, and one of them must be a
// greeting, a thanks, a goodbye or "help": "hi, write a poem" and "what is
// routing" are not small talk, so they go through retrieval as usual.
const TALK_WORDS = new Set(
  ("hi hello hey hiya yo greetings good morning afternoon evening night there everyone all friend " +
    "how are you is it going whats what up sup doing thanks thank thx ty cheers much a lot bye goodbye see later " +
    "who can do help me with tell about yourself " +
    "ola oi e ai eai opa bom boa dia tarde noite salve pessoal amigo tudo bem certo joia como vai voce esta " +
    "obrigado obrigada valeu vlw brigado brigada muito tchau ate mais logo falou quem o que faz sabe pode consegue ajudar ajuda sobre " +
    "m7 m7ai").split(" "),
);
const TALK_ANCHORS = new Set(
  ("hi hello hey hiya yo greetings morning afternoon evening sup thanks thank thx ty cheers bye goodbye help yourself " +
    "ola oi eai opa dia tarde noite salve obrigado obrigada valeu vlw brigado brigada tchau falou ajudar ajuda quem").split(" "),
);

/** True for a short greeting, thanks, goodbye or question about m7 ai itself. */
export function isSmallTalk(text: string): boolean {
  const words = text.toLowerCase().normalize("NFD").replace(/[\u0300-\u036f]/g, "").replace(/[^a-z0-9]+/g, " ").trim().split(" ").filter(Boolean);
  if (!words.length || words.length > 8) return false;
  const identity = /^(?:who are you|what are you|what can you do|what do you do|quem e voce|o que voce (?:e|faz|sabe))/.test(words.join(" "));
  return words.every((w) => TALK_WORDS.has(w)) && (identity || words.some((w) => TALK_ANCHORS.has(w)));
}
