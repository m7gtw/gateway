import { COPY } from "../../copy";
import { listed } from "../../blog/posts";
import { atomResponse } from "../../blog/feeds";

const t = COPY.blog;
export const GET = async () => atomResponse({ title: t.feedTitle, description: t.description, home: "/blog/", self: "/blog/atom.xml", posts: (await listed()).map((l) => l.post) });
