// A shared clock so relative timestamps re-render periodically.
export const clock = $state({ now: Date.now() });
setInterval(() => {
  clock.now = Date.now();
}, 5000);
