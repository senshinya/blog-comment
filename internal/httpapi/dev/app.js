const out = document.getElementById('out');
const $ = (id) => document.getElementById(id);
const show = (x) => { out.textContent = typeof x === 'string' ? x : JSON.stringify(x, null, 2); };

async function api(method, path, body) {
  const res = await fetch(path, {
    method,
    credentials: 'include',
    headers: body ? { 'Content-Type': 'application/json' } : {},
    body: body ? JSON.stringify(body) : undefined,
  });
  const text = await res.text();
  let data;
  try { data = JSON.parse(text); } catch { data = text; }
  show({ status: res.status, data });
  return data;
}

async function refreshMe() {
  const me = await api('GET', '/api/me');
  $('me').textContent = me && me.user
    ? `已登录：${me.user.login}${me.is_owner ? '（博主）' : ''}${me.banned ? '（已封禁）' : ''}`
    : '未登录';
}

$('login').href = '/auth/github/login?return_to=' + encodeURIComponent(location.origin + '/dev');
$('logout').onclick = () => api('POST', '/auth/logout').then(refreshMe);
$('post').onclick = () => {
  const parent = $('parent').value.trim();
  api('POST', '/api/comments', {
    key: $('key').value,
    title: 'Dev Post',
    parent_id: parent ? Number(parent) : null,
    body_md: $('body').value,
  });
};
$('load').onclick = () => api('GET', '/api/pages/thread?key=' + encodeURIComponent($('key').value));
$('react').onclick = () => api('PUT', '/api/reactions', { target_type: 'page', key: $('key').value, title: 'Dev Post', emoji: 'heart' });
$('unreact').onclick = () => api('DELETE', '/api/reactions', { target_type: 'page', key: $('key').value, emoji: 'heart' });
refreshMe();
