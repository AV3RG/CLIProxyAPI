/**
 * Authentication state
 * Migrated from src/modules/login.js and src/core/connection.js of the original project
 */

import { create } from 'zustand';
import { persist, createJSONStorage } from 'zustand/middleware';
import type { AuthState, LoginCredentials, ConnectionStatus } from '@/types';
import { STORAGE_KEY_AUTH } from '@/utils/constants';
import { isCurrentObfuscated } from '@/utils/encryption';
import { optionalLocalStorage } from '@/services/storage/optionalLocalStorage';
import { ObfuscatedStorageService } from '@/services/storage/secureStorage';
import { apiClient } from '@/services/api/client';
import { LegacyBackendError, probeLegacyBackend } from '@/services/api/legacyBackendProbe';
import { useNotificationStore } from './useNotificationStore';
import { useConfigStore } from './useConfigStore';
import { useModelsStore } from './useModelsStore';
import { useQuotaStore } from './useQuotaStore';
import { detectApiBaseFromLocation, normalizeApiBase } from '@/utils/connection';

const authStorage = new ObfuscatedStorageService(() => optionalLocalStorage);

interface AuthStoreState extends AuthState {
  connectionStatus: ConnectionStatus;

  // Actions
  login: (credentials: LoginCredentials) => Promise<void>;
  logout: () => void;
  checkAuth: () => Promise<boolean>;
  restoreSession: () => Promise<boolean>;
  /** Whether restoreSession will try to log in. No side effects; picks splash screen or form at startup. */
  hasRestorableSession: () => boolean;
  updateServerVersion: (version: string | null, buildDate?: string | null) => void;
  updateServerPluginSupport: (supportsPlugin: boolean) => void;
}

let restoreSessionPromise: Promise<boolean> | null = null;

/**
 * Auto login needs a remembered, not logged-out session (the isLoggedIn flag) and a saved key.
 * restoreSession and hasRestorableSession share this check so the splash screen matches what
 * restoreSession actually tries.
 */
export const shouldAttemptAutoLogin = (
  wasLoggedIn: boolean,
  apiBase: string,
  managementKey: string
): boolean => wasLoggedIn && Boolean(apiBase) && Boolean(managementKey);

/**
 * Without a saved key, try connecting with no key first. A server that lists this client under
 * management.trusted-networks accepts it; any other server answers 401 and the form is shown.
 */
export const shouldTryKeylessLogin = (apiBase: string, managementKey: string): boolean =>
  Boolean(apiBase) && !managementKey;

export const useAuthStore = create<AuthStoreState>()(
  persist(
    (set, get) => ({
      // Initial state
      isAuthenticated: false,
      apiBase: '',
      managementKey: '',
      rememberPassword: false,
      serverVersion: null,
      serverBuildDate: null,
      supportsPlugin: false,
      connectionStatus: 'disconnected',

      // Restore the session and log in automatically
      restoreSession: () => {
        if (restoreSessionPromise) return restoreSessionPromise;

        restoreSessionPromise = (async () => {
          const wasLoggedIn = optionalLocalStorage.getItem('isLoggedIn') === 'true';
          const legacyBase =
            authStorage.getItem<string>('apiBase') ||
            authStorage.getItem<string>('apiUrl', { encrypt: true });
          const { apiBase, managementKey, rememberPassword } = get();
          const resolvedBase = normalizeApiBase(
            apiBase || legacyBase || detectApiBaseFromLocation()
          );
          const resolvedKey = managementKey || '';
          const resolvedRememberPassword = rememberPassword;

          set({
            apiBase: resolvedBase,
            managementKey: resolvedKey,
            rememberPassword: resolvedRememberPassword,
          });
          apiClient.setConfig({ apiBase: resolvedBase, managementKey: resolvedKey });

          if (shouldAttemptAutoLogin(wasLoggedIn, resolvedBase, resolvedKey)) {
            try {
              await get().login({
                apiBase: resolvedBase,
                managementKey: resolvedKey,
                rememberPassword: resolvedRememberPassword,
              });
              return true;
            } catch (error) {
              console.warn('Auto login failed:', error);
              return false;
            }
          }

          if (shouldTryKeylessLogin(resolvedBase, resolvedKey)) {
            try {
              await get().login({ apiBase: resolvedBase, managementKey: '', rememberPassword: false });
              return true;
            } catch {
              // The 401 logged out, which forgets the server. The form must keep offering it.
              set({ apiBase: resolvedBase });
              return false;
            }
          }

          return false;
        })();

        return restoreSessionPromise;
      },

      hasRestorableSession: () => {
        const wasLoggedIn = optionalLocalStorage.getItem('isLoggedIn') === 'true';
        const { apiBase, managementKey } = get();
        // Same fallback as restoreSession: the address can always fall back to the current page.
        const base = apiBase || detectApiBaseFromLocation();
        return (
          shouldAttemptAutoLogin(wasLoggedIn, base, managementKey) ||
          shouldTryKeylessLogin(base, managementKey)
        );
      },

      // Log in
      login: async (credentials) => {
        const apiBase = normalizeApiBase(credentials.apiBase);
        const managementKey = credentials.managementKey.trim();
        const rememberPassword = credentials.rememberPassword ?? get().rememberPassword ?? false;

        // A retry with identical credentials still owns a new attempt (and new response events).
        apiClient.setConfig({ apiBase, managementKey }, { newSession: true });
        const attempt = apiClient.getConnectionRevision();
        const isCurrentAttempt = () => attempt === apiClient.getConnectionRevision();

        try {
          set({
            connectionStatus: 'connecting',
            serverVersion: null,
            serverBuildDate: null,
            supportsPlugin: false,
          });
          useConfigStore.getState().clearCache();
          useModelsStore.getState().clearCache();
          useQuotaStore.getState().clearQuotaCache();
          useQuotaStore.getState().clearCodexCreditOverageOperations();

          // Test the connection by fetching the config. Probe for a legacy backend only if v8 routes are missing.
          try {
            await useConfigStore.getState().fetchConfig(true);
          } catch (error) {
            if (
              (error as { status?: number })?.status === 404 &&
              isCurrentAttempt() &&
              (await probeLegacyBackend(apiBase, managementKey)) &&
              isCurrentAttempt()
            ) {
              throw new LegacyBackendError();
            }
            throw error;
          }

          if (!isCurrentAttempt()) {
            throw new DOMException('The management connection changed.', 'AbortError');
          }

          // Logged in
          set({
            isAuthenticated: true,
            apiBase,
            managementKey,
            rememberPassword,
            connectionStatus: 'connected',
          });
          if (rememberPassword) {
            optionalLocalStorage.setItem('isLoggedIn', 'true');
          } else {
            optionalLocalStorage.removeItem('isLoggedIn');
          }
        } catch (error: unknown) {
          // A current 401 may have synchronously logged out. Preserve its original error.
          if (isCurrentAttempt()) set({ connectionStatus: 'error' });
          throw error;
        }
      },

      // Log out
      logout: () => {
        restoreSessionPromise = null;
        useNotificationStore.getState().clearSession();
        apiClient.setConfig({ apiBase: '', managementKey: '' }, { newSession: true });
        useConfigStore.getState().clearCache();
        useModelsStore.getState().clearCache();
        useQuotaStore.getState().clearQuotaCache();
        useQuotaStore.getState().clearCodexCreditOverageOperations();
        set({
          isAuthenticated: false,
          apiBase: '',
          managementKey: '',
          serverVersion: null,
          serverBuildDate: null,
          supportsPlugin: false,
          connectionStatus: 'disconnected',
        });
        optionalLocalStorage.removeItem('isLoggedIn');
      },

      // Check the authentication state
      checkAuth: async () => {
        const { managementKey, apiBase } = get();

        if (!managementKey || !apiBase) {
          return false;
        }

        try {
          // Reconfigure the client
          apiClient.setConfig({ apiBase, managementKey });
          set({ supportsPlugin: false });

          // Verify the connection
          await useConfigStore.getState().fetchConfig();

          set({
            isAuthenticated: true,
            connectionStatus: 'connected',
          });

          return true;
        } catch {
          set({
            isAuthenticated: false,
            connectionStatus: 'error',
            supportsPlugin: false,
          });
          return false;
        }
      },

      // Update the server version
      updateServerVersion: (version, buildDate) => {
        set({
          serverVersion: version || null,
          serverBuildDate: buildDate || null,
        });
      },

      updateServerPluginSupport: (supportsPlugin) => {
        set({ supportsPlugin });
      },
    }),
    {
      name: STORAGE_KEY_AUTH,
      storage: createJSONStorage(() => ({
        getItem: (name) => {
          // Retire all pre-v2 login credentials without decoding or migrating them.
          optionalLocalStorage.removeItem('managementKey');
          const raw = optionalLocalStorage.getItem(name);
          if (!raw || !isCurrentObfuscated(raw)) {
            optionalLocalStorage.removeItem(name);
            optionalLocalStorage.removeItem('isLoggedIn');
            return null;
          }
          const data = authStorage.getItem<AuthStoreState>(name);
          return data ? JSON.stringify(data) : null;
        },
        setItem: (name, value) => {
          authStorage.setItem(name, JSON.parse(value));
        },
        removeItem: (name) => {
          authStorage.removeItem(name);
        },
      })),
      partialize: (state) => ({
        apiBase: state.apiBase,
        ...(state.rememberPassword ? { managementKey: state.managementKey } : {}),
        rememberPassword: state.rememberPassword,
        serverVersion: state.serverVersion,
        serverBuildDate: state.serverBuildDate,
      }),
    }
  )
);

// Listen for the global unauthorized event
if (typeof window !== 'undefined') {
  window.addEventListener('unauthorized', () => {
    useAuthStore.getState().logout();
  });

  window.addEventListener('server-version-update', ((e: CustomEvent) => {
    const detail = e.detail || {};
    useAuthStore.getState().updateServerVersion(detail.version || null, detail.buildDate || null);
  }) as EventListener);

  window.addEventListener('server-plugin-support-update', ((e: CustomEvent) => {
    useAuthStore.getState().updateServerPluginSupport(e.detail?.supportsPlugin === true);
  }) as EventListener);
}
