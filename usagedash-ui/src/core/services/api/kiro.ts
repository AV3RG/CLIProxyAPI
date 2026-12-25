/**
 * Kiro API key import API
 */

import { apiClient } from './client';

export interface KiroAPIKeyImport {
  api_key: string;
  email?: string;
  profile_arn?: string;
}

export interface KiroImportResponse {
  status: 'ok';
  'auth-file'?: string;
  email?: string;
  models?: number;
}

export const kiroApi = {
  importAPIKey: (body: KiroAPIKeyImport) =>
    apiClient.post<KiroImportResponse>('/oauth/import?provider=kiro', body),
};
