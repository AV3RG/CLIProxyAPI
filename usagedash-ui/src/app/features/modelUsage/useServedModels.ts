import { useEffect, useMemo, useState } from 'react';
import { authFilesApi } from '@/services/api';
import { connectionRevision } from '~/lib/resource';

const CONCURRENCY = 4;
const empty: Record<string, string[]> = Object.create(null);

export function useServedModels(files: readonly string[]) {
  const revision = connectionRevision();
  const batch = useMemo(() => ({ revision, files }), [revision, files]);
  const [results, setResults] = useState<{ batch: typeof batch; byFile: Record<string, string[]>; failed: number }>();

  useEffect(() => {
    const queue = batch.files.values();
    const byFile: Record<string, string[]> = Object.create(null);
    let failed = 0;
    let active = true;
    const current = () => active && batch.revision === connectionRevision();
    const worker = async () => {
      for (const name of queue) {
        if (!current()) return;
        try {
          const list = await authFilesApi.getModelsForAuthFile(name);
          byFile[name] = list.map((model) => model.id).filter(Boolean);
        } catch {
          failed++;
        }
        if (!current()) return;
        setResults({ batch, byFile: Object.assign(Object.create(null), byFile), failed });
      }
    };
    const count = Math.min(CONCURRENCY, batch.files.length);
    for (let index = 0; index < count; index++) void worker();
    return () => {
      active = false;
    };
  }, [batch]);

  const { byFile, failed } = results?.batch === batch ? results : { byFile: empty, failed: 0 };
  return { byFile, loading: Object.keys(byFile).length + failed < files.length, failed };
}
