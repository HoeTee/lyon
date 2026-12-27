import React from 'react';
import { RefreshCw, AlertCircle } from 'lucide-react';
import { useAppStore } from '../../state/store';
import { getMessages } from '../../i18n';

interface Props {
  children: React.ReactNode;
  regionName?: string;
  onDismiss?: () => void;
  modal?: boolean;
}

interface State {
  hasError: boolean;
  chunk?: boolean;
}

export class ErrorBoundary extends React.Component<Props, State> {
  constructor(props: Props) {
    super(props);
    this.state = { hasError: false };
  }

  static getDerivedStateFromError(error: unknown): State {
    return { hasError: true, chunk: /ChunkLoadError|loading (?:css )?chunk|dynamically imported module|module script|importing a module|preload CSS|dynamic import/i.test(String(error)) };
  }

  componentDidUpdate(previous: Props) {
    if (this.state.hasError && previous.regionName !== this.props.regionName) this.handleRecover();
  }

  componentDidCatch(error: Error): void {
    // Keep failure isolated to this UI region
    if (typeof console !== 'undefined') {
      console.error(`[Lyon Bruv:${this.props.regionName || 'region'}]`, error);
    }
  }

  handleRecover = () => {
    this.setState({ hasError: false });
  };

  render() {
    if (!this.state.hasError) {
      return this.props.children;
    }
    const locale = useAppStore.getState().locale;
    const t = getMessages(locale);

    return (
      <div className={`${this.props.modal ? "fixed inset-0 z-[100]" : ""} flex flex-col items-center justify-center gap-3 rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-6 text-center shadow-xs`}>
        <div className="flex h-10 w-10 items-center justify-center rounded-full bg-amber-100 text-amber-700 dark:bg-amber-500/15 dark:text-amber-400">
          <AlertCircle className="h-5 w-5" />
        </div>
        <div className="space-y-1">
          <p className="text-sm font-medium text-[var(--text-primary)]">{t.errors.regionTitle}</p>
          <p className="text-xs text-[var(--text-secondary)]">{t.errors.regionDesc}</p>
        </div>
        <button
          type="button"
          onClick={this.state.chunk ? () => window.location.reload() : this.handleRecover}
          className="inline-flex items-center gap-1.5 rounded-xl bg-[var(--accent)] px-3.5 py-1.5 text-xs font-medium text-[var(--accent-fg)] transition hover:opacity-90"
        >
          <RefreshCw className="h-3.5 w-3.5" />
          {this.state.chunk ? (locale === 'zh-CN' ? '重新加载' : 'Reload') : t.errors.reloadRegion}
        </button>
        {this.props.onDismiss && <button onClick={this.props.onDismiss}>{t.common.close}</button>}
      </div>
    );
  }
}
