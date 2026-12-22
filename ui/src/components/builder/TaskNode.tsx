import { memo } from 'react';
import { Handle, Position, type Node, type NodeProps } from '@xyflow/react';
import { CheckCircle2, Clock, AlertCircle, PlayCircle, Trash2, Plus, XCircle, ShieldAlert } from 'lucide-react';
import { cn } from '@/lib/utils';
import { StatusBadge } from '@/components/ui/primitives';

export type TaskNodeData = {
  label: string;
  status: string;
  description?: string;
  agentId?: string;
  provider?: string;
  model?: string;
  requiresApproval?: boolean;
  onEdit?: () => void;
  onDelete?: (id: string) => void;
  onAddChild?: (id: string) => void;
};

const TaskNode = ({ id, data, selected }: NodeProps<Node<TaskNodeData>>) => {
  const status = (data.status || '').toUpperCase();

  const statusIcon = (() => {
    switch (status) {
      case 'COMPLETED': return <CheckCircle2 className="text-success-text shrink-0" size={13} />;
      case 'RUNNING': return <PlayCircle className="text-info-text animate-pulse shrink-0" size={13} />;
      case 'FAILED': return <AlertCircle className="text-danger-text shrink-0" size={13} />;
      case 'CANCELED': return <XCircle className="text-danger-text shrink-0" size={13} />;
      case 'WAITING_FOR_APPROVAL': return <Clock className="text-warning-text shrink-0" size={13} />;
      default: return <Clock className="text-muted-foreground shrink-0" size={13} />;
    }
  })();

  const spineColor = (() => {
    switch (status) {
      case 'COMPLETED': return 'border-l-success-text';
      case 'RUNNING': return 'border-l-info-text';
      case 'FAILED':
      case 'CANCELED': return 'border-l-danger-text';
      case 'WAITING_FOR_APPROVAL': return 'border-l-warning-text';
      default: return 'border-l-border-strong';
    }
  })();

  const headerWash = (() => {
    switch (status) {
      case 'COMPLETED': return 'bg-success-bg/55';
      case 'RUNNING': return 'bg-info-bg/55';
      case 'FAILED':
      case 'CANCELED': return 'bg-danger-bg/55';
      case 'WAITING_FOR_APPROVAL': return 'bg-warning-bg/65';
      default: return 'bg-secondary/55';
    }
  })();

  return (
    <div
      className={cn(
        'w-[278px] rounded-md bg-card border border-l-[4px] transition-all flex flex-col text-left',
        spineColor,
        selected
          ? 'border-primary ring-2 ring-primary/25 shadow-[var(--shadow-elevated)]'
          : 'border-border-strong/90 shadow-[var(--shadow-card)] hover:border-primary/65 hover:shadow-[var(--shadow-card-hover)]'
      )}
    >
      <Handle
        type="target"
        position={Position.Left}
        className="!w-2.5 !h-2.5 !rounded-sm !bg-card !border-2 !border-primary shadow-xs"
      />

      <div className={cn('px-3.5 py-2 border-b border-border/75 rounded-tr-[5px] flex items-center justify-between gap-2', headerWash)}>
        <div className="flex items-center gap-1.5 min-w-0">
          {statusIcon}
          <span className="font-mono text-[10px] font-medium uppercase tracking-[0.11em] text-foreground/85 truncate">
            {data.provider || (data.agentId ? 'saved agent' : 'unassigned')}
          </span>
          {data.requiresApproval && (
            <span
              title="Requires manual approval before execution"
              className="inline-flex items-center gap-0.5 font-mono text-[10px] uppercase tracking-wider px-1.5 py-0.5 rounded-sm bg-gold-soft border border-gold-border text-warning-text shrink-0"
            >
              <ShieldAlert size={9} /> Gate
            </span>
          )}
        </div>
        <div className="flex items-center gap-0.5 shrink-0">
          {data.onAddChild && (
            <button
              type="button"
              onClick={(e) => {
                e.stopPropagation();
                data.onAddChild?.(id);
              }}
              className="text-muted-foreground hover:text-primary hover:bg-card/80 transition-colors p-1 rounded-sm"
              title="Add connected child task"
              aria-label={`Add child task to ${data.label}`}
            >
              <Plus size={12} />
            </button>
          )}
          <button
            type="button"
            onClick={(e) => {
              e.stopPropagation();
              data.onDelete?.(id);
            }}
            className="text-muted-foreground hover:text-danger-text hover:bg-danger-bg transition-colors p-1 rounded-sm"
            title="Delete task"
            aria-label={`Delete task ${data.label}`}
          >
            <Trash2 size={12} />
          </button>
        </div>
      </div>

      <div className="px-3.5 py-3.5 space-y-2">
        <div className="font-display text-[16px] font-medium text-foreground leading-snug truncate">
          {data.label}
        </div>

        {data.description && (
          <p className="text-[11px] text-muted-foreground line-clamp-2 leading-snug">
            {data.description}
          </p>
        )}

        <div className="pt-2 border-t border-border/60 flex items-center justify-between gap-2">
          {data.provider && data.model ? (
            <span className="font-mono text-[10px] text-muted-foreground truncate">
              {data.model}
            </span>
          ) : data.agentId ? (
            <span className="font-mono text-[10px] text-info-text truncate" title={`Bound to saved agent ${data.agentId}`}>
              agent: {data.agentId}
            </span>
          ) : (
            <span className="font-mono text-[10px] text-warning-text inline-flex items-center gap-1 truncate">
              <AlertCircle size={10} className="shrink-0" /> No model
            </span>
          )}
          <StatusBadge status={status || 'PENDING'} className="text-[10px] px-1.5 py-0.5" />
        </div>
      </div>

      <Handle
        type="source"
        position={Position.Right}
        className="!w-2.5 !h-2.5 !rounded-sm !bg-card !border-2 !border-primary shadow-xs"
      />
    </div>
  );
};

export default memo(TaskNode);
