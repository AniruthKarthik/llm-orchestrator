import { useEffect, useState, type FormEvent } from 'react';
import { Users } from 'lucide-react';
import { ErrorAlert } from '@/components/ui/primitives';
import api from '@/api/client';

interface Member {
  id: string;
  role: string;
  kind: 'user' | 'service' | 'sso';
}

const roles = ['reader', 'builder', 'operator', 'approver'];
const field = 'h-9 rounded-md border border-input bg-background px-3 text-sm text-foreground placeholder:text-muted-foreground focus:outline-none focus:border-primary focus:ring-2 focus:ring-primary/20 transition-colors';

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
    <section className="editorial-card-static p-6 space-y-4 border-t-[2px] border-t-primary">
      <div>
        <h2 className="text-base font-semibold text-foreground flex items-center gap-2">
          <Users size={17} className="text-primary" /> Workspace members
        </h2>
        <p className="text-xs text-muted-foreground mt-0.5">
          All members can read workspace data. Builders edit workflows, operators manage runs, and approvers review tasks. Service keys work through the API and CLI.
        </p>
      </div>
      <form className="flex flex-wrap gap-2" onSubmit={create}>
        <input className={field} name="id" aria-label="Member ID" placeholder="Member ID" required maxLength={128} />
        <select className={field} name="kind" aria-label="Identity type" value={kind} onChange={event => setKind(event.target.value)}>
          <option>user</option>
          <option>service</option>
          <option>sso</option>
        </select>
        {kind === 'sso' && (
          <input className={field} name="subject" aria-label="SSO subject" placeholder="Identity provider subject" required maxLength={255} />
        )}
        <select className={field} name="role" aria-label="New member role">{options}</select>
        <button disabled={busy || !!issued} className="h-9 rounded-md bg-primary text-primary-foreground px-3.5 text-xs font-medium hover:bg-primary-hover transition-colors disabled:opacity-50">
          {kind === 'sso' ? 'Add SSO member' : 'Issue key'}
        </button>
      </form>
      {message && <ErrorAlert message={message} />}
      {issued && (
        <div className="rounded-lg border border-warning-border bg-warning-bg p-3.5 space-y-2 text-xs text-warning-text">
          <p className="font-semibold">Save the key for {issued.member.id} now. It is shown once.</p>
          <code className="block break-all select-all rounded-md border border-warning-border bg-card px-3 py-2 text-foreground font-mono">
            {issued.key}
          </code>
          <button type="button" className="font-semibold underline" onClick={() => setIssued(undefined)}>Dismiss key</button>
        </div>
      )}
      <div className="divide-y divide-border">
        {members.map(member => (
          <div key={member.id} className="flex flex-wrap items-center gap-3 py-3 text-xs">
            <span className="flex-1 break-all font-medium text-foreground">
              {member.id} <span className="text-muted-foreground font-normal">· {member.kind}</span>
            </span>
            <select
              className={field}
              aria-label={`Role for ${member.id}`}
              value={member.role}
              disabled={busy}
              onChange={event => update(member.id, event.target.value)}
            >
              {options}
            </select>
            <button
              type="button"
              disabled={busy}
              className="rounded-md border border-danger-border bg-danger-bg px-2.5 py-1.5 text-xs font-medium text-danger-text hover:opacity-90 disabled:opacity-50"
              onClick={() => revoke(member.id)}
            >
              Revoke
            </button>
          </div>
        ))}
      </div>
    </section>
  );
}
