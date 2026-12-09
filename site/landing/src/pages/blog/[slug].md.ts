import type { APIRoute } from "astro";
import { postPaths } from "../../blog/routes";
import { posts } from "../../blog/posts";
import { linkResolver } from "../../blog/links";
import { postTwin } from "../../blog/twin";
import type { Post } from "../../blog/select";

export const getStaticPaths = () => postPaths();
export const GET: APIRoute = async ({ props }) => new Response(postTwin((props as { post: Post }).post, linkResolver(await posts())));
