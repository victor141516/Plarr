import { onScopeDispose } from "vue";
import { measureNetworkBandwidth } from "./bandwidthProbe";
import { isAbortError } from "./playerBootstrap";

const INTERVAL_MILLISECONDS = 30_000;
const VALIDITY_MILLISECONDS = 45_000;

/**
 * Measures the connection apart from the stream, whose own throughput says
 * little when its segments come from a cache or are still being encoded.
 */
export function useNetworkProbe(url: string, onMeasured: () => void) {
  let bandwidth = 0;
  let validUntil = 0;
  let timer: number | undefined;
  const controller = new AbortController();

  function measure(): void {
    measureNetworkBandwidth(url, controller.signal)
      .then((measured) => {
        if (controller.signal.aborted) return;
        bandwidth = measured;
        validUntil = Date.now() + VALIDITY_MILLISECONDS;
        onMeasured();
      })
      .catch((error: unknown) => {
        if (!isAbortError(error))
          console.warn("Bandwidth probe unavailable", error);
      });
  }

  function start(): void {
    measure();
    window.clearInterval(timer);
    timer = window.setInterval(measure, INTERVAL_MILLISECONDS);
  }

  function stop(): void {
    window.clearInterval(timer);
    controller.abort();
  }

  onScopeDispose(stop);

  return {
    /** Latest measurement in bits per second, or 0 once it is out of date. */
    recent: () => (Date.now() < validUntil ? bandwidth : 0),
    start,
    stop,
  };
}
