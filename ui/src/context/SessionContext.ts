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
  signOut: () => Promise<void>;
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
  signOut: async () => {},
});

export function useSession(): SessionInfo {
  return useContext(SessionContext);
}
