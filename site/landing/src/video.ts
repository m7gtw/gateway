// The hero tour video slot. While VIDEO is
// null the section is not rendered and the page reads complete without it.
// To change the video, set the files here (self-hosted under /_site/video/,
// preload "none" with a poster; no captions, the texts are in the picture) and the page, its
// CSP (media-src 'self') and the analytics (bindVideo) pick it up.
export interface Video {
  id: string;
  src: string;
  poster: string;
}

// The 40 s tour (cut v4d with the AI opening B1). Files are named by
// the first 10 hex digits of their SHA-256: /_site/* is served immutable.
export const VIDEO: Video | null = {
  id: "tour-v4d",
  src: "/_site/video/tour-fd48932194.mp4",
  poster: "/_site/video/tour-fa32945ff6.webp",
};
