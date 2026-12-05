export function periodChange(current: number, previous: number): string {
  if (previous === 0) {
    return current === 0
      ? "No value in either period"
      : "No baseline in previous period";
  }
  const delta = Math.round(((current - previous) / previous) * 100);
  return `${delta >= 0 ? "+" : ""}${delta}% vs previous period`;
}

export function successRateChange(
  success: number,
  requests: number,
  previousSuccess: number,
  previousRequests: number,
): string {
  if (previousRequests === 0) return "No requests in previous period";
  const currentRate = requests === 0 ? 0 : success / requests;
  const previousRate = previousSuccess / previousRequests;
  const points = Math.round((currentRate - previousRate) * 100);
  return `${points >= 0 ? "+" : ""}${points} pp vs previous period`;
}
