// Provider batch storage (provider_batches): the console side of
// providers[].batch, the Cloud Storage or S3 prefixes a Vertex AI or
// Bedrock batch job reads and writes, and the Bedrock service role.

export type ProviderBatchStorage = {
  input_uri?: string;
  output_uri?: string;
  role_arn?: string;
  storage_url?: string;
  control_url?: string;
};

export const providerBatchFields: {
  key: keyof ProviderBatchStorage;
  label: string;
  placeholder: string;
  bedrockOnly?: boolean;
}[] = [
  {
    key: "input_uri",
    label: "Batch input prefix",
    placeholder: "gs://bucket/in or s3://bucket/in",
  },
  {
    key: "output_uri",
    label: "Batch output prefix",
    placeholder: "gs://bucket/out or s3://bucket/out",
  },
  {
    key: "role_arn",
    label: "Batch service role ARN (Bedrock)",
    placeholder: "arn:aws:iam::111122223333:role/bedrock-batch",
    bedrockOnly: true,
  },
  {
    key: "storage_url",
    label: "Object storage endpoint (optional)",
    placeholder: "https://storage.googleapis.com",
  },
  {
    key: "control_url",
    label: "Bedrock control endpoint (optional)",
    placeholder: "https://bedrock.us-east-1.amazonaws.com",
    bedrockOnly: true,
  },
];

// The field sent with a provider save: the storage when any value is set,
// null to clear a stored one, nothing when there was none.
export function providerBatchPayload(
  draft: ProviderBatchStorage,
  stored: boolean,
): { batch?: ProviderBatchStorage | null } {
  const clean = (v?: string) => (v || "").trim() || undefined;
  const batch: ProviderBatchStorage = {
    input_uri: clean(draft.input_uri),
    output_uri: clean(draft.output_uri),
    role_arn: clean(draft.role_arn),
    storage_url: clean(draft.storage_url),
    control_url: clean(draft.control_url),
  };
  for (const key of Object.keys(batch) as (keyof ProviderBatchStorage)[]) {
    if (batch[key] === undefined) delete batch[key];
  }
  if (Object.keys(batch).length) return { batch };
  return stored ? { batch: null } : {};
}
