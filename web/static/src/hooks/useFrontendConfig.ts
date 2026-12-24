import { useEffect, useState } from 'react';
import { apiClient } from '../api/client';
import type { FrontendConfig } from '../types';

export interface FrontendVersion {
  version: string;
  commit: string;
  buildTime: string;
}

export function useFrontendConfig() {
  const [config, setConfig] = useState<FrontendVersion | null>(null);

  useEffect(() => {
    let cancelled = false;

    apiClient
      .getFrontendConfig()
      .then((cfg: FrontendConfig) => {
        if (cancelled) return;
        setConfig({
          version: cfg.version ?? '',
          commit: cfg.commit ?? '',
          buildTime: cfg.build_time ?? '',
        });
      })
      .catch(() => {
        // Do not fail when the config is unavailable — just do not show the version
        if (!cancelled) setConfig(null);
      });

    return () => {
      cancelled = true;
    };
  }, []);

  return config;
}