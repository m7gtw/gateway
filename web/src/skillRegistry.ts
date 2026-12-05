type SkillFile = { path: string; content: string };
export type SkillDefinition = {
  id: string;
  team: string;
  name: string;
  description?: string;
  disabled: boolean;
  published: boolean;
  allowed_teams: string[];
  files: SkillFile[];
  provenance?: {
    source_url: string;
    immutable_ref: string;
    files_sha256?: string;
  };
  signature?: { key_id: string; value: string };
};
export type SkillEntry = {
  id: string;
  team: string;
  name: string;
  description: string;
  version: number;
  current_revision: number;
  published_revision: number | null;
  revision_count: number;
  source: string;
  disabled: boolean;
  deleted: boolean;
  base_fingerprint: string;
  current_base_fingerprint: string;
  base_changed: boolean;
  references_active: boolean;
  owner_active: boolean;
  content_hash: string;
  updated_at?: string;
};
type SkillRevision = {
  revision: number;
  content_hash: string;
  files_sha256: string;
  source: string;
  created_at?: string;
};
export type SkillVersion = SkillRevision & { skill: SkillDefinition };
export type SkillDetail = {
  entry: SkillEntry;
  skill: SkillDefinition;
  files_sha256: string;
  declared_base?: SkillDefinition;
  signature_status?: "unsigned" | "verified" | "untrusted_key" | "invalid";
  signature_key_id?: string;
  signing_required?: boolean;
};
export type SkillPage = {
  items: SkillEntry[];
  total: number;
  limit: number;
  offset: number;
  truncated: boolean;
};
export type SkillHistory = { entry: SkillEntry; items: SkillRevision[] };
export type SkillGuard = { version: number; base_fingerprint: string };
export const skillPath = (id: string) => `/skills/${encodeURIComponent(id)}`;
export const skillGuard = (entry: SkillEntry): SkillGuard => ({
  version: entry.version,
  base_fingerprint: entry.current_base_fingerprint,
});
export const newSkill = (): SkillDefinition => ({
  id: "",
  team: "",
  name: "",
  description: "",
  disabled: false,
  published: false,
  allowed_teams: [],
  files: [
    {
      path: "SKILL.md",
      content: "# Skill\n\nDescribe the task, inputs and expected result.\n",
    },
  ],
});
const object = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === "object" && !Array.isArray(v);
const strings = (v: unknown): v is string[] =>
  Array.isArray(v) && v.every((x) => typeof x === "string");
const integer = (v: unknown) => Number.isSafeInteger(v) && Number(v) >= 0;
const bytes = (v: string) => new TextEncoder().encode(v).byteLength;
const utf8 = (v: string) =>
  !/[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/u.test(
    v,
  );
const text = (v: string, multiline = false) =>
  utf8(v) &&
  !(multiline ? /[\x00-\x08\x0B\x0C\x0E-\x1F\x7F]/ : /[\x00-\x1F\x7F]/).test(v);
export function skillError(v: SkillDefinition): string {
  if (
    !/^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$/.test(v.id) ||
    !/^[a-z][a-z0-9_-]{1,63}$/.test(v.team) ||
    !v.name ||
    bytes(v.name) > 128 ||
    !text(v.name) ||
    bytes(v.description || "") > 2048 ||
    !text(v.description || "", true)
  )
    return "Use a valid skill ID, existing owner team ID, name up to 128 bytes and description up to 2,048 bytes.";
  if (
    v.allowed_teams.length > 20 ||
    new Set(v.allowed_teams).size !== v.allowed_teams.length ||
    v.allowed_teams.some((id) => !/^[a-z][a-z0-9_-]{1,63}$/.test(id))
  )
    return "Grant at most 20 unique existing team IDs. Owner membership alone never grants reading.";
  if (
    v.files.length < 1 ||
    v.files.length > 32 ||
    !v.files.some((f) => f.path === "SKILL.md")
  )
    return "Include SKILL.md and at most 32 text files.";
  const paths = new Set<string>();
  let total = 0;
  for (const file of v.files) {
    if (
      !/^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$/.test(file.path) ||
      file.path
        .split("/")
        .some((part) => !part || part === "." || part === "..") ||
      !/\.(md|txt|json|ya?ml)$/i.test(file.path) ||
      paths.has(file.path) ||
      !text(file.content, true) ||
      bytes(file.content) > 16384
    )
      return "Files require unique safe relative paths and valid text up to 16 KiB each (.md, .txt, .json, .yaml, .yml).";
    paths.add(file.path);
    total += bytes(file.content);
  }
  if (total > 131072) return "Total file content must not exceed 128 KiB.";
  if (v.provenance) {
    try {
      const url = new URL(v.provenance.source_url);
      if (
        url.protocol !== "https:" ||
        url.username ||
        url.password ||
        url.search ||
        url.hash ||
        bytes(v.provenance.source_url) > 2048 ||
        !/^(?:[a-f0-9]{40}|[a-f0-9]{64})$/.test(v.provenance.immutable_ref)
      )
        return "Provenance requires an HTTPS source without credentials/query/fragment and a 40- or 64-character immutable SHA.";
    } catch {
      return "Use a valid HTTPS provenance source.";
    }
  }
  if (
    v.signature &&
    (!/^[a-z0-9][a-z0-9._-]{0,63}$/.test(v.signature.key_id) ||
      !/^[A-Za-z0-9+/]{86}==$/.test(v.signature.value))
  )
    return "A signature needs the publisher key ID and the base64 Ed25519 signature printed by skillsign.";
  return "";
}
function validDefinition(v: unknown): v is SkillDefinition {
  return (
    object(v) &&
    ["id", "team", "name"].every((k) => typeof v[k] === "string") &&
    (v.description === undefined || typeof v.description === "string") &&
    typeof v.disabled === "boolean" &&
    typeof v.published === "boolean" &&
    strings(v.allowed_teams) &&
    Array.isArray(v.files) &&
    v.files.every(
      (f) =>
        object(f) &&
        typeof f.path === "string" &&
        typeof f.content === "string",
    ) &&
    (v.provenance === undefined ||
      (object(v.provenance) &&
        typeof v.provenance.source_url === "string" &&
        typeof v.provenance.immutable_ref === "string" &&
        (v.provenance.files_sha256 === undefined ||
          typeof v.provenance.files_sha256 === "string"))) &&
    (v.signature === undefined ||
      (object(v.signature) &&
        typeof v.signature.key_id === "string" &&
        typeof v.signature.value === "string")) &&
    !skillError(v as SkillDefinition)
  );
}
function validSkillEntry(v: unknown): v is SkillEntry {
  return (
    object(v) &&
    [
      "id",
      "team",
      "name",
      "description",
      "source",
      "base_fingerprint",
      "current_base_fingerprint",
      "content_hash",
    ].every((k) => typeof v[k] === "string") &&
    ["version", "current_revision", "revision_count"].every((k) =>
      integer(v[k]),
    ) &&
    (v.published_revision === null || integer(v.published_revision)) &&
    [
      "disabled",
      "deleted",
      "base_changed",
      "owner_active",
      "references_active",
    ].every((k) => typeof v[k] === "boolean")
  );
}
export function validSkillPage(
  v: unknown,
  limit: number,
  offset: number,
): v is SkillPage {
  if (!object(v) || !Array.isArray(v.items)) return false;
  // The page's items are the skills[] of the YAML, one entry each.
  const skills: unknown[] = v.items;
  return (
    skills.length <= limit &&
    skills.every(validSkillEntry) &&
    integer(v.total) &&
    v.limit === limit &&
    v.offset === offset &&
    typeof v.truncated === "boolean"
  );
}
export function validSkillDetail(
  v: unknown,
  id: string,
  scope: string[] | null,
): v is SkillDetail {
  if (
    !object(v) ||
    !validSkillEntry(v.entry) ||
    v.entry.id !== id ||
    !validDefinition(v.skill) ||
    v.skill.id !== id ||
    v.skill.team !== v.entry.team ||
    typeof v.files_sha256 !== "string" ||
    !/^[a-f0-9]{64}$/.test(v.files_sha256)
  )
    return false;
  if (
    v.declared_base !== undefined &&
    (scope !== null ||
      !validDefinition(v.declared_base) ||
      v.declared_base.id !== id)
  )
    return false;
  return (
    scope === null ||
    (!v.entry.disabled &&
      !v.entry.deleted &&
      !v.entry.base_changed &&
      v.entry.owner_active &&
      v.entry.references_active &&
      v.entry.published_revision !== null &&
      v.skill.allowed_teams.length > 0 &&
      v.skill.allowed_teams.every((team) => scope.includes(team)))
  );
}
function validSkillRevision(v: unknown): v is SkillRevision {
  return (
    object(v) &&
    integer(v.revision) &&
    ["content_hash", "files_sha256", "source"].every(
      (k) => typeof v[k] === "string",
    ) &&
    (v.created_at === undefined || typeof v.created_at === "string")
  );
}
export function validSkillHistory(v: unknown, id: string): v is SkillHistory {
  return (
    object(v) &&
    validSkillEntry(v.entry) &&
    v.entry.id === id &&
    Array.isArray(v.items) &&
    v.items.length <= 100 &&
    v.items.every(validSkillRevision)
  );
}
export function validSkillVersion(
  v: unknown,
  id: string,
  team: string,
  revision: number,
  scope: string[] | null,
): v is SkillVersion {
  if (!object(v)) return false;
  const definition = v.skill;
  return (
    validSkillRevision(v) &&
    v.revision === revision &&
    validDefinition(definition) &&
    definition.id === id &&
    definition.team === team &&
    (scope === null ||
      (definition.allowed_teams.length > 0 &&
        definition.allowed_teams.every((id) => scope.includes(id))))
  );
}
