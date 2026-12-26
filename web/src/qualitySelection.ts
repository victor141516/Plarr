/** What the viewer chose, as opposed to what is currently playing. */
export type QualitySelection =
  | { kind: "auto" }
  | { kind: "level"; index: number }
  | { kind: "original" };
