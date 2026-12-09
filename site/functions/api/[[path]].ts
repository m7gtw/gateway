// Every other /api/ address: a JSON 404, so no static fallback or
// directory listing ever answers under /api/.
import { fail } from "../../api/http.ts";

export const onRequest = () => fail(404, "not_found");
