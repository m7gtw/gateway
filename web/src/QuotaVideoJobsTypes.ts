export type VideoJob = {
  outputs?: string[];
  id: string;
  model: string;
  team_id: string;
  state: string;
  seconds: number;
  variant: string;
  version: number;
  request_id: string;
  trace_id: string;
  reservation_id?: string;
  created_at: string;
  updated_at: string;
  // The key owner captured at creation (video_job_owner).
  owner_kind?: "user" | "workload";
  owner_id?: string;
};
export function validVideoJob(value: unknown): value is VideoJob {
  if (!value || typeof value !== "object") return false;
  const j = value as Record<string, unknown>;
  return (
    (j.owner_kind === undefined ||
      ((j.owner_kind === "user" || j.owner_kind === "workload") &&
        typeof j.owner_id === "string" &&
        j.owner_id.length > 0 &&
        j.owner_id.length <= 128)) &&
    (j.outputs === undefined ||
      (Array.isArray(j.outputs) &&
        j.outputs.length === 1 &&
        j.outputs.every(validVideoOutput))) &&
    typeof j.id === "string" &&
    /^[a-f0-9]{32}$/.test(j.id) &&
    typeof j.model === "string" &&
    j.model.length > 0 &&
    j.model.length <= 128 &&
    typeof j.team_id === "string" &&
    typeof j.state === "string" &&
    [
      "submitting",
      "queued",
      "running",
      "succeeded",
      "failed",
      "cancelled",
      "deleted",
      "unknown",
    ].includes(j.state) &&
    typeof j.seconds === "number" &&
    Number.isInteger(j.seconds) &&
    j.seconds >= 2 &&
    j.seconds <= 10 &&
    j.variant === "runway_gen45_mp4" &&
    typeof j.version === "number" &&
    Number.isSafeInteger(j.version) &&
    j.version >= 1 &&
    typeof j.request_id === "string" &&
    typeof j.trace_id === "string" &&
    (j.reservation_id === undefined ||
      (typeof j.reservation_id === "string" &&
        /^[a-f0-9]{32}$/.test(j.reservation_id))) &&
    typeof j.created_at === "string" &&
    Number.isFinite(Date.parse(j.created_at)) &&
    typeof j.updated_at === "string" &&
    Number.isFinite(Date.parse(j.updated_at))
  );
}

export function validVideoOutput(value: unknown): value is string {
  if (
    typeof value !== "string" ||
    value.length > 8192 ||
    /[\\\x00-\x20\x7f]/.test(value)
  )
    return false;
  try {
    const u = new URL(value);
    return (
      u.protocol === "https:" &&
      !!u.hostname &&
      !u.username &&
      !u.password &&
      !u.hash &&
      !u.hostname.includes(":") &&
      !/^\d+\.\d+\.\d+\.\d+$/.test(u.hostname) &&
      u.hostname !== "localhost" &&
      !u.hostname.endsWith(".localhost")
    );
  } catch {
    return false;
  }
}

export async function readVideoMetadata(response: Response): Promise<unknown> {
  if (!response.body) throw new Error("Missing video metadata");
  const reader = response.body.getReader();
  const chunks: Uint8Array[] = [];
  let size = 0;
  try {
    while (true) {
      const part = await reader.read();
      if (part.done) break;
      size += part.value.byteLength;
      if (size > 131072) {
        await reader.cancel();
        throw new Error("Video metadata exceeds 128 KiB");
      }
      chunks.push(part.value);
    }
  } finally {
    reader.releaseLock();
  }
  const combined = new Uint8Array(size);
  let offset = 0;
  for (const chunk of chunks) {
    combined.set(chunk, offset);
    offset += chunk.length;
  }
  return JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(combined));
}
