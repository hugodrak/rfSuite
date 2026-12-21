// Same-origin backend API helpers.
async function req(method, path, body) {
  const r = await fetch(path, {
    method,
    headers: body ? { 'Content-Type': 'application/json' } : undefined,
    body: body ? JSON.stringify(body) : undefined,
    cache: 'no-store',
  });
  if (!r.ok) throw new Error((await r.text()).trim() || `${r.status} ${r.statusText}`);
  return r.json();
}

export const api = {
  get: (p) => req('GET', p),
  put: (p, b) => req('PUT', p, b),
  post: (p, b) => req('POST', p, b),
};
