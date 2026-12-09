import { homeMarkdown } from "../twin";
export const GET = () => new Response(homeMarkdown());
