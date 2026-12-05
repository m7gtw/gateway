export function UsageTagFields({
  enabled,
  tags = "",
  onTags,
  dimension,
  onDimension,
}: {
  enabled: boolean;
  tags?: string;
  onTags: (value: string) => void;
  dimension?: string;
  onDimension?: (value: string) => void;
}) {
  if (!enabled) return null;
  return (
    <>
      <label className="usage-tag-field">
        Exact tag filters JSON
        <input
          aria-label="Exact tag filters JSON"
          value={tags}
          maxLength={2048}
          placeholder={'{"environment":"production"}'}
          onChange={(e) => onTags(e.target.value)}
          autoComplete="off"
        />
      </label>
      {onDimension && (
        <label className="usage-tag-field">
          Tag breakdown dimension
          <input
            aria-label="Tag breakdown dimension"
            value={dimension || ""}
            maxLength={64}
            placeholder="environment"
            onChange={(e) => onDimension(e.target.value)}
            autoComplete="off"
          />
        </label>
      )}
    </>
  );
}
