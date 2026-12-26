import type { Delivery } from "./sourcePlan";

/** Chooses how to begin, or nothing when the browser cannot play at all. */
export function chooseInitialPlayback(options: {
  originalRequested: boolean;
  originalSupported: boolean;
  adaptiveCodecSupported: boolean;
  hlsJsSupported: boolean;
  nativeHlsSupported: boolean;
}): Delivery | undefined {
  if (options.originalRequested && options.originalSupported) return "original";
  if (!options.adaptiveCodecSupported && options.originalSupported)
    return "original";
  if (options.hlsJsSupported) return "adaptive";
  if (options.nativeHlsSupported) return "native-hls";
  if (options.originalSupported) return "original";
}
