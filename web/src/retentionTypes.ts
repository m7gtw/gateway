type RetentionPolicy = {
  retain_days: number;
  batch_size: number;
  interval: string;
};
export type RetentionView = {
  metadata_retention: { revision: number };
  base_fingerprint: string;
  base: RetentionPolicy;
  effective: RetentionPolicy;
  source: string;
  version: number;
  base_conflict: boolean;
  next_run_at: string | null;
  last_run_at: string | null;
  last_cutoff: string | null;
  deleted_usage: number;
  deleted_receipts: number;
};
export type RetentionDraft = {
  policy: RetentionPolicy;
  version: number;
  fingerprint: string;
  confirmed: boolean;
  revert: boolean;
};
export type RetentionPreview = {
  policy_version: number;
  base_fingerprint: string;
  retain_days: number;
  cutoff: string | null;
  sample_limit: number;
  eligible_usage_sample: number;
  eligible_receipts_sample: number;
  truncated: boolean;
  preserving: boolean;
};
