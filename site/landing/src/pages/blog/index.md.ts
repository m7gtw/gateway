import { listed } from "../../blog/posts";
import { indexTwin } from "../../blog/twin";

export const GET = async () => new Response(indexTwin(await listed()));
