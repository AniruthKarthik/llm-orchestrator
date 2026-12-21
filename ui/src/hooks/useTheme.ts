import { useContext } from 'react';
import { ThemeContext, type Theme, type ThemeContextValue } from '@/context/ThemeContext';

export type { Theme };

export function useTheme(): ThemeContextValue {
  const ctx = useContext(ThemeContext);
  if (!ctx) {
    throw new Error('useTheme must be used within ThemeProvider');
  }
  return ctx;
}
