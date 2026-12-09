import { COPY } from "../../copy";
import { listed } from "../../blog/posts";
import { rssResponse } from "../../blog/feeds";

const t = COPY.blog;
export const GET = async () => rssResponse({ title: t.feedTitle, description: t.description, home: "/blog/", self: "/blog/rss.xml", posts: (await listed()).map((l) => l.post) });
