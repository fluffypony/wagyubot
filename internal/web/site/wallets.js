// The wallets of this browser. Newer ones announce themselves (EIP-6963); older ones only
// set window.ethereum.
const announced = new Map();
addEventListener("eip6963:announceProvider", (e) => announced.set(e.detail.info.uuid, e.detail));

/** Asks the wallets to announce themselves. */
export const lookForWallets = () => dispatchEvent(new Event("eip6963:requestProvider"));

/** The wallets found so far, each with info.name, info.icon and its provider. */
export function wallets() {
  if (announced.size) return [...announced.values()];
  return window.ethereum ? [{ info: { name: "Browser wallet" }, provider: window.ethereum }] : [];
}
