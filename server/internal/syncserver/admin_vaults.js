(() => {
  "use strict";

  const form = document.getElementById("create-vault");
  if (!form) return;

  const button = form.querySelector("button");
  const password = document.getElementById("vault-password");
  const confirmation = document.getElementById("vault-password-confirmation");
  const status = document.getElementById("vault-create-status");
  if (!window.crypto?.subtle || !window.scrypt?.scrypt) {
    status.textContent = "Open the dashboard at its loopback URL in a browser with Web Crypto support.";
    return;
  }

  const encode = new TextEncoder();
  const hex = (bytes) => Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");

  button.disabled = false;
  form.addEventListener("submit", async (event) => {
    event.preventDefault();
    if (button.disabled) return;
    if (password.value !== confirmation.value) {
      status.textContent = "The vault passwords do not match.";
      confirmation.focus();
      return;
    }

    button.disabled = true;
    status.textContent = "Preparing vault encryption…";
    const passwordBytes = encode.encode(password.value.normalize("NFKC"));
    const salt = hex(crypto.getRandomValues(new Uint8Array(16)));
    const saltBytes = encode.encode(salt);
    let key;
    try {
      // Match the native Sync v3 verifier. Only the salt and verifier are submitted.
      key = await window.scrypt.scrypt(passwordBytes, saltBytes, 32768, 8, 1, 32);
      const baseKey = await crypto.subtle.importKey("raw", key, "HKDF", false, ["deriveBits"]);
      const verifier = await crypto.subtle.deriveBits({
        name: "HKDF",
        hash: "SHA-256",
        salt: saltBytes,
        info: encode.encode("ObsidianKeyHash"),
      }, baseKey, 256);
      form.elements.salt.value = salt;
      form.elements.keyhash.value = hex(new Uint8Array(verifier));
      password.value = "";
      confirmation.value = "";
      form.submit();
    } catch {
      status.textContent = "Could not prepare vault encryption. Try again.";
      button.disabled = false;
    } finally {
      passwordBytes.fill(0);
      key?.fill(0);
    }
  });
})();
