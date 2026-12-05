export type LicenseView = {
  status:
    | "absent"
    | "valid"
    | "expired"
    | "not_yet_valid"
    | "disabled"
    | "unavailable"
    | "activation_required"
    | "clock_rollback";
  source: "default" | "yaml" | "console" | null;
  fingerprint?: string;
  license_id?: string;
  expires_at: number | null;
  enterprise_available: boolean;
  kind?: "trial";
  activated_at?: number;
  configuration_read_only?: boolean;
};
export type LicenseSnapshot = { version: number; license: LicenseView };

function validTimestamp(value: unknown): value is number {
  return (
    Number.isSafeInteger(value) &&
    (value as number) > 0 &&
    (value as number) <= 253402300799
  );
}

export function readLicenseSnapshot(raw: unknown): LicenseSnapshot {
  if (!raw || typeof raw !== "object" || Array.isArray(raw))
    throw new Error("Unavailable license metadata");
  const r = raw as Record<string, unknown>;
  if (
    Object.keys(r).some((k) => k !== "version" && k !== "license") ||
    !Number.isSafeInteger(r.version) ||
    (r.version as number) < 0
  )
    throw new Error("Unavailable license metadata");
  const v = r.license;
  if (!v || typeof v !== "object" || Array.isArray(v))
    throw new Error("Unavailable license metadata");
  const x = v as Record<string, unknown>;
  const trial = x.kind === "trial";
  const activated = x.activated_at !== undefined;
  if (
    Object.keys(x).some(
      (k) =>
        ![
          "status",
          "source",
          "fingerprint",
          "license_id",
          "expires_at",
          "enterprise_available",
          "kind",
          "activated_at",
          "configuration_read_only",
        ].includes(k),
    ) ||
    ![
      "absent",
      "valid",
      "expired",
      "not_yet_valid",
      "disabled",
      "unavailable",
      "activation_required",
      "clock_rollback",
    ].includes(x.status as string) ||
    ![null, "default", "yaml", "console"].includes(x.source as null | string) ||
    typeof x.enterprise_available !== "boolean" ||
    x.enterprise_available !== (x.status === "valid") ||
    !(x.expires_at === null || validTimestamp(x.expires_at)) ||
    (x.fingerprint !== undefined &&
      (typeof x.fingerprint !== "string" ||
        !/^[a-f0-9]{64}$/.test(x.fingerprint))) ||
    (x.license_id !== undefined &&
      (typeof x.license_id !== "string" ||
        !/^[A-Za-z0-9_-]{1,128}$/.test(x.license_id))) ||
    (x.kind !== undefined && !trial) ||
    (x.configuration_read_only !== undefined &&
      typeof x.configuration_read_only !== "boolean") ||
    (x.status === "valid" && x.configuration_read_only === true) ||
    (activated && (!trial || !validTimestamp(x.activated_at))) ||
    ((x.status === "activation_required" || x.status === "clock_rollback") &&
      !trial) ||
    (trial &&
      (["absent", "disabled"].includes(x.status as string) ||
        (activated &&
          (!validTimestamp(x.expires_at) ||
            (x.expires_at as number) - (x.activated_at as number) !==
              14 * 24 * 60 * 60)) ||
        (["valid", "expired", "clock_rollback"].includes(x.status as string) &&
          !activated) ||
        (["expired", "clock_rollback"].includes(x.status as string) &&
          x.configuration_read_only !== true) ||
        (x.status === "activation_required" &&
          (activated || x.expires_at !== null)) ||
        (!activated && x.expires_at !== null)))
  )
    throw new Error("Unavailable license metadata");
  return raw as LicenseSnapshot;
}
