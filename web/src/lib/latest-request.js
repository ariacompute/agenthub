// A request-sequence guard for views that overwrite reactive state after an
// await. Without one, the last response to *arrive* wins even when it belongs
// to a filter the operator already replaced — the table then disagrees with
// the selected filter. Every caller takes a token before its request and must
// re-check it before touching any state.
export function createLatestRequest() {
  let latest = 0
  return {
    // Mark a new request as the current one; its token goes with the request.
    start() {
      return ++latest
    },
    // The current token, for callers that must also notice a *different*
    // request family replacing the dataset (e.g. reload vs. load-more).
    current() {
      return latest
    },
    // True only while no newer request has been started.
    isLatest(token) {
      return token === latest
    },
  }
}
