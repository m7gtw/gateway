import { legalMarkdown } from "../twin";
export const GET = () => new Response(legalMarkdown("terms"));
