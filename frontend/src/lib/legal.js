// Published Terms and Privacy Policy, set per deployment. Signup asks for
// agreement only when both exist; null until then.
const terms = import.meta.env.VITE_TERMS_URL;
const privacy = import.meta.env.VITE_PRIVACY_URL;

export const LEGAL_URLS = terms && privacy ? { terms, privacy } : null;
