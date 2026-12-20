import { useEffect, useState, type FormEvent } from 'react';
import api from '@/api/client';

interface Member {
  id: string;
  role: string;
  kind: 'user' | 'service' | 'sso';
}

const roles = ['reader', 'builder', 'operator', 'approver'];
const field = 'rounded-md border border-border bg-background px-3 py-2 text-sm';

export function WorkspaceMembers() {
  const [members, setMembers] = useState<Member[]>([]);
  const [issued, setIssued] = useState<{ member: Member; key: string }>();
  const [message, setMessage] = useState('');
  const [busy, setBusy] = useState(false);
  const [kind, setKind] = useState('user');

  useEffect(() => {
    const controller = new AbortController();
    api.get<Member[]>('/members', { signal: controller.signal })
      .then(({ data }) => setMembers(data))
      .catch((err) => { if (!controller.signal.aborted) setMessage(err.message); });
    return () => controller.abort();
  }, []);

  async function change(action: () => Promise<void>) {
    setBusy(true);
    setMessage('');
    try {
      await action();
    } catch (err) {
      setMessage(err instanceof Error ? err.message : 'Unable to update members');
    } finally {
      setBusy(false);
    }
  }

  function create(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = event.currentTarget;
    const values = Object.fromEntries(new FormData(form));
    void change(async () => {
      const { data } = await api.post('/members', values);
      setMembers(current => [...current, data.member]);
      if (data.key) setIssued(data);
      form.reset();
      setKind('user');
    });
  }

  function revoke(id: string) {
    if (!window.confirm(`Revoke access for ${id} and close their live connections?`)) return;
    void change(async () => {
      await api.delete('/members/' + encodeURIComponent(id));
      setMembers(current => current.filter(item => item.id !== id));
      if (issued?.member.id === id) setIssued(undefined);
    });
  }

  function update(id: string, role: string) {
    void change(async () => {
      await api.put('/members/' + encodeURIComponent(id), { role });
      setMembers(current => current.map(item => item.id === id ? { ...item, role } : item));
    });
  }

  const options = roles.map(role => <option key={role}>{role}</option>);
  return (
    <section className="rounded-lg border border-border bg-card p-5 space-y-4">
      <h2 className="font-semibold">Workspace members</h2>
      <p className="text-sm text-muted-foreground">
        All members can read workspace data. Builders edit workflows, operators manage runs and approvers review tasks.
        Service keys work through the API and CLI.
      </p>
      <form className="flex flex-wrap gap-2" onSubmit={create}>
        <input className={field} name="id" aria-label="Member ID" placeholder="Member ID" required maxLength={128} />
        <select className={field} name="kind" aria-label="Identity type" value={kind} onChange={event => setKind(event.target.value)}><option>user</option><option>service</option><option>sso</option></select>
        {kind === 'sso' && <input className={field} name="subject" aria-label="SSO subject" placeholder="Identity provider subject" required maxLength={255} />}
        <select className={field} name="role" aria-label="New member role">{options}</select>
        <button disabled={busy || !!issued} className="rounded-md bg-primary text-primary-foreground px-3 disabled:opacity-50">{kind === 'sso' ? 'Add SSO member' : 'Issue key'}</button>
      </form>
      {message && <p role="alert" className="text-red-600">{message}</p>}
      {issued && <div className="bg-muted rounded-md p-3 space-y-2">
        <p>Save the key for {issued.member.id} now. It is shown once.</p>
        <code className="block break-all select-all">{issued.key}</code>
        <button className="underline" onClick={() => setIssued(undefined)}>Dismiss key</button>
      </div>}
      {members.map(member => <div key={member.id} className="flex flex-wrap items-center gap-3 border-t border-border pt-3">
        <span className="flex-1 break-all">{member.id} · {member.kind}</span>
        <select className={field} aria-label={`Role for ${member.id}`} value={member.role} disabled={busy}
          onChange={event => update(member.id, event.target.value)}>{options}</select>
        <button disabled={busy} className="text-red-600" onClick={() => revoke(member.id)}>Revoke</button>
      </div>)}
    </section>
  );
}
