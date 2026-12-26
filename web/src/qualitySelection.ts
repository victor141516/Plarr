/** What the viewer chose, as opposed to what is currently playing. */
export type QualitySelection =
  | { kind: "auto" }
  | { kind: "level"; index: number }
  | { kind: "original" };

/** Reads a value of the quality menu. */
export function selectionFromMenu(value: string): QualitySelection {
  if (value === "Original") return { kind: "original" };
  if (value === "Auto") return { kind: "auto" };
  return { kind: "level", index: Number(value) };
}

/** The menu marks the active entry with a number: -1 is Auto, -2 Original. */
export function menuLevel(selection: QualitySelection): number {
  switch (selection.kind) {
    case "auto":
      return -1;
    case "original":
      return -2;
    case "level":
      return selection.index;
  }
}
