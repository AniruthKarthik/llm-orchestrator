import { createContext, useContext } from 'react';

export interface SessionInfo {
  authenticated: boolean;
  role: string;
  memberId: string;
  workspaceId: string;
  membersEnabled: boolean;
  composeEditing: boolean;
  csrfToken: string;
  ssoEnabled: boolean;
}

export const SessionContext = createContext<SessionInfo>({
  authenticated: false,
  role: '',
  memberId: '',
  workspaceId: 'default',
  membersEnabled: false,
  composeEditing: false,
  csrfToken: '',
  ssoEnabled: false,
});

export function useSession(): SessionInfo {
  return useContext(SessionContext);
}
