import React, { Suspense, useMemo, useState } from 'react';
import { ErrorBoundary } from '@code/common';
import { invalidateRemoteModule, loadRemoteModule } from '../utils/moduleLoader';

interface DynamicRemoteAppProps {
  entry: string;
  moduleKey: string;
  title: string;
  isEmbedded?: boolean;
  cacheBust?: boolean;
  reloadNonce?: number;
  onReload?: () => void;
}

export const DynamicRemoteApp: React.FC<DynamicRemoteAppProps> = ({
  entry,
  moduleKey,
  title,
  isEmbedded = true,
  cacheBust = false,
  reloadNonce = 0,
  onReload,
}) => {
  const [retryTick, setRetryTick] = useState(0);
  const effectiveNonce = reloadNonce + retryTick;

  const LazyApp = useMemo(() => {
    return React.lazy<React.ComponentType<{ isEmbedded?: boolean }>>(async () => {
      try {
        const mod = await loadRemoteModule(entry, './App', {
          cacheBust: cacheBust || retryTick > 0,
          nonce: effectiveNonce > 0 ? effectiveNonce : undefined,
        });
        const Component = mod.default || mod.App || mod;
        return { default: Component };
      } catch (err: any) {
        console.error(`[DynamicRemoteApp] Failed to load module "${moduleKey}" from "${entry}":`, err);
        return {
          default: () => (
            <div style={{ padding: '6rem 2rem', display: 'flex', flexDirection: 'column', alignItems: 'center', gap: '1.25rem', color: 'var(--text-secondary)' }}>
              <div style={{ fontSize: '2.5rem' }}>⚠️</div>
              <h3 style={{ margin: 0, color: 'var(--text-color)', fontSize: '1.25rem' }}>
                加载 {title} 失败
              </h3>
              <p style={{ maxWidth: '540px', textAlign: 'center', margin: 0, fontSize: '0.9rem', color: 'var(--text-secondary)', wordBreak: 'break-all' }}>
                无法从 <code>{entry}</code> 加载远程微前端资源。请检查目标微服务是否正常启动、是否开启 CORS 且反向代理配置正确。
              </p>
              <div style={{ display: 'flex', gap: '0.75rem', marginTop: '0.5rem' }}>
                <button
                  type="button"
                  className="btn btn-primary"
                  onClick={() => {
                    invalidateRemoteModule(entry);
                    if (onReload) {
                      onReload();
                    }
                    setRetryTick((t) => t + Date.now());
                  }}
                >
                  清缓存重试
                </button>
                <button
                  type="button"
                  className="btn"
                  onClick={() => window.location.reload()}
                >
                  刷新页面
                </button>
              </div>
            </div>
          ),
        };
      }
    });
  }, [entry, moduleKey, title, cacheBust, effectiveNonce, retryTick, onReload]);

  return (
    <ErrorBoundary key={`eb-${moduleKey}-${effectiveNonce}`}>
      <Suspense
        fallback={
          <div style={{ padding: '8rem 2rem', display: 'flex', flexDirection: 'column', alignItems: 'center', gap: '1.25rem', color: 'var(--text-secondary)' }}>
            <div className="spinner"></div>
            <span style={{ fontSize: '0.95rem' }}>正在加载 {title} 微应用...</span>
          </div>
        }
      >
        <LazyApp isEmbedded={isEmbedded} />
      </Suspense>
    </ErrorBoundary>
  );
};
