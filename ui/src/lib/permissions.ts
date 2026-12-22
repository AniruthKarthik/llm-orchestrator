/**
 * Role capability helpers derived strictly from internal/api/members.go.
 * Backend RBAC remains the authority; these helpers keep UI affordances accurate.
 */
export interface RoleCapabilities {
  canAuthor: boolean;      // owner, builder
  canOperate: boolean;     // owner, operator
  canApprove: boolean;     // owner, approver
  canInstantiate: boolean; // owner, builder, operator
  canValidate: boolean;    // owner, builder, operator
  isOwner: boolean;        // owner
  isReaderOnly: boolean;   // reader (or unknown non-privileged)
}

export function getCapabilities(role: string | undefined): RoleCapabilities {
  const r = (role ?? '').toLowerCase();
  // When auth is disabled in dev mode, server returns role "owner".
  const isOwner = r === 'owner';
  const canAuthor = isOwner || r === 'builder';
  const canOperate = isOwner || r === 'operator';
  const canApprove = isOwner || r === 'approver';
  const canInstantiate = isOwner || r === 'builder' || r === 'operator';
  const canValidate = canInstantiate;
  return {
    canAuthor,
    canOperate,
    canApprove,
    canInstantiate,
    canValidate,
    isOwner,
    isReaderOnly: r !== '' && !canAuthor && !canOperate && !canApprove,
  };
}

