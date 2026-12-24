import { createElement, Fragment } from "react";

// Bind once so the production bundle can minify the factory name at each
// call site. React's CommonJS export names cannot be shortened.
export const element = createElement;
export const fragment = Fragment;
