import { useCallback, useEffect, useMemo, useRef, useState, type ChangeEvent } from 'react';
import { AlertCircle, Download, Eye, FileWarning, KeyRound, Pause, Pencil, Play, Plus, RefreshCw, Search, Trash2, Upload, UserPlus, Users } from 'lucide-react';
import { Button, Chip, Input, Modal, ModalBody, ModalContent, ModalFooter, ModalHeader, Pagination, Skeleton, Table, TableBody, TableCell, TableColumn, TableHeader, TableRow, Textarea, Tooltip, useDisclosure } from '@heroui/react';
import { EmptyState, PageShell } from '../components/PageShell';
import { useToast } from '../components/Toast';
import { apiFetch, apiStream, type Account, type AccountCredentialImportResponse, type AccountJob, type AccountJobItem, type DevicePoolStatus, errorMessage, formatDateTime, formatTokens, jsonRequest } from '../api';

const statusMeta = {
  active: { label: '正常', color: 'success' as const },
  paused: { label: '已暂停', color: 'warning' as const },
  error: { label: '异常', color: 'danger' as const },
  syncing: { label: '同步中', color: 'primary' as const },
  banned: { label: '已封禁', color: 'danger' as const },
};

const statusOrder: Record<keyof typeof statusMeta, number> = {
  active: 0,
  paused: 1,
  error: 2,
  syncing: 2,
  banned: 3,
};

function modelIsFree(model: Account['models'][number]) {
  return Boolean(model.ads) || (model.pricing?.input === 0 && model.pricing?.output === 0);
}

function accountIsBanned(account: Account) {
  return account.status === 'banned' || (account.status === 'error' && /suspended/i.test(account.last_error || ''));
}

function accountStatusKey(account: Account): keyof typeof statusMeta {
  if (account.status === 'active' && !account.enabled) {
    return 'paused';
  }
  return account.status;
}

function accountDisplayName(account: Account) {
  const name = (account.name || '').trim();
  const email = (account.user.email || '').trim();
  const localPart = email.includes('@') ? email.slice(0, email.indexOf('@')) : email;
  if (!name || /^capy user$/i.test(name)) {
    return localPart || name || account.id;
  }
  return name;
}

type RefreshProgress = { label: string; detail?: string; current: number; total: number };

type AccountSyncProgress = {
  completed: number;
  total: number;
  succeeded: number;
  failed: number;
  id?: string;
  name?: string;
  error?: string;
};

type AccountSyncResult = {
  total: number;
  succeeded: number;
  failed: number;
  failures: Array<{ id: string; name: string; error: string }>;
};

function normalizeAccount(account: Account): Account {
  return {
    ...account,
    models: Array.isArray(account.models) ? account.models : [],
    devices: Array.isArray(account.devices) ? account.devices : [],
  };
}

function connectedDevices(account: Account) {
  return (account.devices || []).filter((device) => device.connected);
}

const jobTypeLabel: Record<AccountJob['type'], string> = {
  register: '自动注册',
  import_credentials: '邮箱密码导入',
};

const jobStatusMeta: Record<AccountJob['status'], { label: string; color: 'primary' | 'success' | 'warning' | 'danger' }> = {
  running: { label: '进行中', color: 'primary' },
  completed: { label: '已完成', color: 'success' },
  partial: { label: '部分完成', color: 'warning' },
  failed: { label: '失败', color: 'danger' },
};

const jobItemStatusMeta: Record<AccountJobItem['status'], { label: string; color: 'default' | 'primary' | 'success' | 'danger' }> = {
  pending: { label: '等待中', color: 'default' },
  running: { label: '进行中', color: 'primary' },
  completed: { label: '成功', color: 'success' },
  failed: { label: '失败', color: 'danger' },
};

function parseCredentialLines(value: string) {
  const rows: Array<{ email: string; password: string }> = [];
  const seen = new Set<string>();
  for (const rawLine of value.split(/\r?\n/)) {
    const line = rawLine.trim();
    if (!line || line.startsWith('#')) continue;
    let email = '';
    let password = '';
    for (const separator of ['----', '\t', '|', ',']) {
      const index = line.indexOf(separator);
      if (index > 0) {
        email = line.slice(0, index).trim();
        password = line.slice(index + separator.length).trim();
        break;
      }
    }
    if (!email) {
      const match = line.match(/^(\S+@\S+)\s+(.+)$/);
      if (match) {
        email = match[1].trim();
        password = match[2].trim();
      }
    }
    if (!email || !password) continue;
    const lower = email.toLowerCase();
    if (seen.has(lower)) continue;
    seen.add(lower);
    rows.push({ email, password });
  }
  return rows;
}

function downloadTextFile(filename: string, content: string, type: string) {
  const blob = new Blob([content], { type });
  const url = URL.createObjectURL(blob);
  const anchor = document.createElement('a');
  anchor.href = url;
  anchor.download = filename;
  document.body.appendChild(anchor);
  anchor.click();
  anchor.remove();
  URL.revokeObjectURL(url);
}

function csvCell(value: string | number | undefined | null) {
  const text = String(value ?? '');
  return /[",\n\r]/.test(text) ? `"${text.replace(/"/g, '""')}"` : text;
}

function downloadJobJSON(job: AccountJob) {
  const payload = {
    job_id: job.id,
    type: job.type,
    status: job.status,
    total: job.total,
    succeeded: job.succeeded,
    failed: job.failed,
    created_at: job.created_at,
    finished_at: job.finished_at || null,
    accounts: job.items.map((item) => ({
      email: item.email,
      password: item.password || '',
      name: item.name || item.user?.name || '',
      note: item.note || '',
      proxy: item.proxy || '',
      status: item.status,
      error: item.error || '',
      account_id: item.account_id || '',
      user_id: item.user?.id || '',
      org_id: item.org_id || '',
      models: item.models || 0,
      devices: item.devices || 0,
    })),
  };
  downloadTextFile(`capy2api-${job.type}-${job.id}.json`, JSON.stringify(payload, null, 2), 'application/json;charset=utf-8');
}

function downloadJobCSV(job: AccountJob) {
  const header = ['email', 'password', 'name', 'status', 'account_id', 'user_id', 'org_id', 'models', 'devices', 'error', 'note', 'proxy'];
  const lines = [header.join(',')];
  for (const item of job.items) {
    lines.push([
      item.email,
      item.password || '',
      item.name || item.user?.name || '',
      item.status,
      item.account_id || '',
      item.user?.id || '',
      item.org_id || '',
      item.models || 0,
      item.devices || 0,
      item.error || '',
      item.note || '',
      item.proxy || '',
    ].map(csvCell).join(','));
  }
  downloadTextFile(`capy2api-${job.type}-${job.id}.csv`, `\uFEFF${lines.join('\r\n')}\r\n`, 'text/csv;charset=utf-8');
}

export default function AccountsPage() {
  const [accounts, setAccounts] = useState<Account[]>([]);
  const [query, setQuery] = useState('');
  const [statusFilter, setStatusFilter] = useState<Account['status'] | ''>('');
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(10);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState('');
  const importInput = useRef<HTMLInputElement>(null);
  const [deleting, setDeleting] = useState<Account | null>(null);
  const [editing, setEditing] = useState<Account | null>(null);
  const [editName, setEditName] = useState('');
  const [editNote, setEditNote] = useState('');
  const [detailAccount, setDetailAccount] = useState<Account | null>(null);
  const [loginName, setLoginName] = useState('');
  const [loginNote, setLoginNote] = useState('');
  const [loginCookie, setLoginCookie] = useState('');
  const [loginSessionID, setLoginSessionID] = useState('');
  const [jobs, setJobs] = useState<AccountJob[]>([]);
  const [detailJob, setDetailJob] = useState<AccountJob | null>(null);
  const [jobsOpen, setJobsOpen] = useState(false);
  const [devicePool, setDevicePool] = useState<DevicePoolStatus | null>(null);
  const [poolBusy, setPoolBusy] = useState(false);
  const [refreshProgress, setRefreshProgress] = useState<RefreshProgress | null>(null);
  const [credentialLines, setCredentialLines] = useState('');
  const [credentialNote, setCredentialNote] = useState('');
  const credentialFileInput = useRef<HTMLInputElement>(null);
  const hadRunningJob = useRef(false);
  const loginModal = useDisclosure();
  const deleteModal = useDisclosure();
  const cleanupModal = useDisclosure();
  const [cleanupPaused, setCleanupPaused] = useState(true);
  const [cleanupError, setCleanupError] = useState(true);
  const editModal = useDisclosure();
  const detailModal = useDisclosure();
  const jobDetailModal = useDisclosure();
  const credentialImportModal = useDisclosure();
  const { showToast } = useToast();

  const load = useCallback(async () => {
    try {
      const response = await apiFetch<{ data: Account[] }>('/api/accounts');
      setAccounts((response.data || []).map(normalizeAccount));
      setError('');
    } catch (requestError) {
      setError(requestError instanceof Error ? requestError.message : '无法加载账号');
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => { void load(); }, [load]);

  const loadJobs = useCallback(async () => {
    try {
      const response = await apiFetch<{ data: AccountJob[] }>('/api/account-jobs');
      const list = response.data || [];
      setJobs(list);
      const running = list.some((job) => job.status === 'running');
      if (hadRunningJob.current && !running) await load();
      hadRunningJob.current = running;
    } catch {
      // Job history is optional for the accounts page.
    }
  }, [load]);

  const loadPool = useCallback(async () => {
    try {
      const status = await apiFetch<DevicePoolStatus>('/api/device-pool');
      setDevicePool(status);
    } catch {
      // Device pool status is optional when the Docker socket is unavailable.
    }
  }, []);

  const poolContainers = devicePool?.containers ?? [];
  const poolSignature = poolContainers.map((container) => `${container.account_id}:${container.state}`).join('|');
  useEffect(() => {
    if (!poolSignature) return;
    void load();
  }, [poolSignature, load]);

  useEffect(() => { void loadJobs(); void loadPool(); }, [loadJobs, loadPool]);


  useEffect(() => {
    const timer = window.setInterval(() => { void loadPool(); }, 5000);
    return () => window.clearInterval(timer);
  }, [loadPool]);

  useEffect(() => {
    if (!jobs.some((job) => job.status === 'running')) return;
    const timer = window.setInterval(() => { void loadJobs(); }, 1500);
    return () => window.clearInterval(timer);
  }, [jobs, loadJobs]);

  const filtered = useMemo(() => {
    const normalized = query.trim().toLowerCase();
    return accounts
      .filter((account) => {
        const matchesQuery = !normalized
          || account.name.toLowerCase().includes(normalized)
          || accountDisplayName(account).toLowerCase().includes(normalized)
          || (account.user.email || '').toLowerCase().includes(normalized)
          || (account.user.username || '').toLowerCase().includes(normalized)
          || account.id.includes(normalized)
          || (account.org_id || '').toLowerCase().includes(normalized)
          || (account.note || '').toLowerCase().includes(normalized);
        return matchesQuery && (!statusFilter || accountStatusKey(account) === statusFilter);
      })
      .sort((left, right) => {
        const leftGroup = statusOrder[accountStatusKey(left)];
        const rightGroup = statusOrder[accountStatusKey(right)];
        if (leftGroup !== rightGroup) {
          return leftGroup - rightGroup;
        }
        return Number(connectedDevices(right).length > 0) - Number(connectedDevices(left).length > 0);
      });
  }, [accounts, query, statusFilter]);
  const totalPages = Math.max(1, Math.ceil(filtered.length / pageSize));
  const paginated = useMemo(() => filtered.slice((page - 1) * pageSize, page * pageSize), [filtered, page, pageSize]);

  useEffect(() => {
    setPage((current) => Math.min(current, totalPages));
  }, [totalPages]);

  const openLoginImport = () => {
    setLoginName('');
    setLoginNote('');
    setLoginCookie('');
    setLoginSessionID('');
    loginModal.onOpen();
  };

  const openJobDetail = (job: AccountJob) => {
    setDetailJob(job);
    jobDetailModal.onOpen();
  };

  const reconcileDevicePool = async () => {
    setPoolBusy(true);
    setRefreshProgress({ label: '正在刷新设备池', detail: '正在校准设备容器', current: 0, total: 1 });
    try {
      await apiFetch<DevicePoolStatus>('/api/device-pool/reconcile', jsonRequest('POST', {}));
      setRefreshProgress({ label: '正在刷新设备池', detail: '正在同步容器状态', current: 1, total: 1 });
      await new Promise((resolve) => window.setTimeout(resolve, 1200));
      await Promise.all([loadPool(), load()]);
      showToast('success', '设备池已刷新', '正在按配置启动或切换设备容器');
    } catch (requestError) {
      showToast('error', '刷新设备池失败', errorMessage(requestError, '请确认网关容器已挂载 Docker Socket'));
    } finally {
      setPoolBusy(false);
      setRefreshProgress(null);
    }
  };

  const openCredentialImport = () => {
    setCredentialLines('');
    setCredentialNote('');
    credentialImportModal.onOpen();
  };

  const handleCredentialFile = async (event: ChangeEvent<HTMLInputElement>) => {
    const file = event.target.files?.[0];
    event.target.value = '';
    if (!file) return;
    if (file.size > 2 * 1024 * 1024) {
      showToast('error', '文件过大', '请选择不超过 2 MB 的账号文本文件');
      return;
    }
    try {
      const text = await file.text();
      let rows: string[] = [];
      try {
        const parsed: unknown = JSON.parse(text);
        const source = Array.isArray(parsed)
          ? parsed
          : parsed && typeof parsed === 'object' && Array.isArray((parsed as { accounts?: unknown }).accounts)
            ? (parsed as { accounts: unknown[] }).accounts
            : [];
        rows = source.flatMap((entry) => {
          if (!entry || typeof entry !== 'object') return [];
          const item = entry as { email?: unknown; password?: unknown };
          return typeof item.email === 'string' && typeof item.password === 'string' ? [`${item.email},${item.password}`] : [];
        });
      } catch {
        rows = text.split(/\r?\n/);
      }
      const next = rows.join('\n').trim();
      if (!next) {
        showToast('error', '文件没有可用账号', '支持每行“邮箱,密码”或包含 email/password 的 JSON 数组');
        return;
      }
      setCredentialLines((current) => current.trim() ? `${current.trim()}\n${next}` : next);
      showToast('success', '文件已读取', `已从“${file.name}”追加账号列表`);
    } catch (requestError) {
      showToast('error', '读取文件失败', errorMessage(requestError, '请检查文件内容'));
    }
  };

  const startCredentialImport = async () => {
    const accountsToImport = parseCredentialLines(credentialLines);
    if (accountsToImport.length === 0) {
      showToast('error', '无法导入账号', '每行填写“邮箱,密码”或“邮箱----密码”');
      return;
    }
    setBusy('import-credentials-job');
    try {
      const job = await apiFetch<AccountJob>('/api/accounts/import-credentials', jsonRequest('POST', {
        accounts: accountsToImport.map((item) => ({ ...item, note: credentialNote.trim() })),
      }));
      credentialImportModal.onClose();
      setCredentialLines('');
      setCredentialNote('');
      hadRunningJob.current = true;
      setJobs((current) => [job, ...current.filter((item) => item.id !== job.id)]);
      showToast('success', '导入任务已开始', `正在后台登录并同步 ${accountsToImport.length} 个账号`);
    } catch (requestError) {
      showToast('error', '启动导入任务失败', errorMessage(requestError, '请稍后重试'));
    } finally {
      setBusy('');
    }
  };

  const importLogin = async () => {
    const cookie = loginCookie.trim();
    if (!cookie) {
      showToast('error', '无法导入登录态', '请填写 Capy 的 __client cookie');
      return;
    }
    setBusy('import-login');
    try {
      const account = await apiFetch<Account>('/api/accounts/login-import', jsonRequest('POST', {
        name: loginName.trim(),
        note: loginNote.trim(),
        cookie,
        session_id: loginSessionID.trim(),
      }));
      loginModal.onClose();
      await load();
      if (account.status === 'error') {
        showToast('error', '登录态已保存但同步失败', account.last_error || '请稍后点击同步重试');
      } else {
        showToast('success', '登录态导入成功', `“${account.name}”已同步组织、设备与模型`);
      }
    } catch (requestError) {
      showToast('error', '导入登录态失败', errorMessage(requestError, '请检查 __client cookie 是否有效'));
    } finally {
      setBusy('');
    }
  };

  const syncAccount = async (account: Account) => {
    setBusy(`sync:${account.id}`);
    setRefreshProgress({ label: '正在刷新账号', detail: `正在刷新“${account.name}”`, current: 0, total: 1 });
    try {
      await apiFetch(`/api/accounts/${account.id}/sync`, jsonRequest('POST'));
      setRefreshProgress({ label: '正在刷新账号', detail: `“${account.name}”已完成`, current: 1, total: 1 });
      await load();
      showToast('success', '刷新成功', `“${account.name}”状态、设备与模型已更新`);
    } catch (requestError) {
      setRefreshProgress({ label: '正在刷新账号', detail: `“${account.name}”刷新失败`, current: 1, total: 1 });
      await load();
      showToast('error', '刷新失败', `“${account.name}”：${errorMessage(requestError, '未知错误')}`);
    } finally {
      setBusy('');
      setRefreshProgress(null);
    }
  };

  const openEdit = (account: Account) => {
    setEditing(account);
    setEditName(accountDisplayName(account));
    setEditNote(account.note || '');
    editModal.onOpen();
  };

  const saveAccount = async () => {
    if (!editing) return;
    const name = editName.trim();
    if (!name) {
      showToast('error', '无法保存账号', '账号名称不能为空');
      return;
    }
    setBusy(`edit:${editing.id}`);
    try {
      await apiFetch(`/api/accounts/${editing.id}`, jsonRequest('PATCH', { name, note: editNote.trim() }));
      editModal.onClose();
      setEditing(null);
      await load();
      showToast('success', '账号已更新', `“${name}”的账号信息已保存`);
    } catch (requestError) {
      showToast('error', '保存账号失败', errorMessage(requestError, '请稍后重试'));
    } finally {
      setBusy('');
    }
  };

  const exportCredentials = async (account?: Account) => {
    const exportBusyKey = account ? `export:${account.id}` : 'export';
    setBusy(exportBusyKey);
    try {
      const exportPath = account ? `/api/accounts/${encodeURIComponent(account.id)}/export` : '/api/accounts/export';
      const response = await fetch(exportPath, { headers: { Accept: 'application/json' }, credentials: 'same-origin' });
      if (!response.ok) {
        let message = `导出失败 (${response.status})`;
        try {
          const body = await response.json() as { error?: string; message?: string };
          message = body.error || body.message || message;
        } catch {
          // Keep the status-based fallback.
        }
        if (response.status === 401) window.dispatchEvent(new Event('capy2api:unauthorized'));
        throw new Error(message);
      }
      const blob = await response.blob();
      const url = URL.createObjectURL(blob);
      const anchor = document.createElement('a');
      anchor.href = url;
      anchor.download = account ? `capy2api-credentials-${account.id}-v2.json` : 'capy2api-credentials-v2.json';
      document.body.appendChild(anchor);
      anchor.click();
      anchor.remove();
      URL.revokeObjectURL(url);
      showToast('success', '导出成功', account ? `“${account.name}”的登录态已下载，请妥善保管文件` : `${accounts.length} 个账号登录态已下载，请妥善保管文件`);
    } catch (requestError) {
      showToast('error', '导出失败', errorMessage(requestError, '请稍后重试'));
    } finally {
      setBusy('');
    }
  };

  const importCredentials = async (event: ChangeEvent<HTMLInputElement>) => {
    const files = Array.from(event.target.files || []);
    event.target.value = '';
    if (files.length === 0) return;
    const maxBundleSize = 4 * 1024 * 1024;
    const totalSize = files.reduce((size, file) => size + file.size, 0);
    if (totalSize > maxBundleSize) {
      showToast('error', '导入失败', '所选凭据文件合计不能超过 4 MB');
      return;
    }
    setBusy('import');
    try {
      const bundles = await Promise.all(files.map(async (file) => {
        let payload: unknown;
        try {
          payload = JSON.parse(await file.text());
        } catch {
          throw new Error(`“${file.name}”不是有效的 JSON`);
        }
        if (!payload || typeof payload !== 'object' || Array.isArray(payload)) {
          throw new Error(`“${file.name}”不是有效的凭据包`);
        }
        const bundle = payload as { version?: unknown; accounts?: unknown };
        if (bundle.version !== 2 || !Array.isArray(bundle.accounts)) {
          throw new Error(`“${file.name}”不是受支持的 v2 凭据包`);
        }
        return bundle;
      }));
      const accountsToImport = bundles.flatMap((bundle) => bundle.accounts || []);
      if (accountsToImport.length === 0) {
        throw new Error('所选凭据包不包含账号');
      }
      const payload = { version: 2, exported_at: new Date().toISOString(), accounts: accountsToImport };
      if (new TextEncoder().encode(JSON.stringify(payload)).length > maxBundleSize) {
        throw new Error('合并后的凭据包不能超过 4 MB');
      }
      const result = await apiFetch<AccountCredentialImportResponse>('/api/accounts/import', jsonRequest('POST', payload));
      await load();
      if (result.errors?.length) {
        showToast('error', '导入部分完成', `${result.imported} 个账号成功，${result.errors.length} 个账号失败；请检查文件后重试`);
      } else {
        showToast('success', '导入成功', `${result.imported} 个账号登录态已保存并同步`);
      }
    } catch (requestError) {
      showToast('error', '导入失败', errorMessage(requestError, '请稍后重试'));
    } finally {
      setBusy('');
    }
  };

  const runBatchSync = async () => {
    if (accounts.length === 0) return;
    const total = accounts.length;
    setBusy('sync:all');
    setRefreshProgress({ label: '正在一键刷新账号', detail: `正在并行刷新 ${total} 个账号（10 线程）`, current: 0, total });
    try {
      let result: AccountSyncResult | null = null;
      await apiStream<AccountSyncProgress | AccountSyncResult>('/api/accounts/sync-all', jsonRequest('POST'), (event, payload) => {
        if (event === 'progress') {
          const progress = payload as AccountSyncProgress;
          const failedText = progress.failed ? ` · 失败 ${progress.failed}` : '';
          const currentName = progress.name || progress.id || '';
          setRefreshProgress({
            label: '正在一键刷新账号',
            detail: `已完成 ${progress.completed}/${progress.total}${failedText}${currentName ? ` · 最近完成：${currentName}` : ''}`,
            current: progress.completed,
            total: progress.total,
          });
        } else if (event === 'done') {
          result = payload as AccountSyncResult;
        }
      });
      const finalResult = result as AccountSyncResult | null;
      if (!finalResult) {
        throw new Error('刷新任务未返回完成结果');
      }
      setRefreshProgress({ label: '正在一键刷新账号', detail: `已完成 ${finalResult.total}/${finalResult.total}${finalResult.failed ? ` · 失败 ${finalResult.failed}` : ''}`, current: finalResult.total, total: finalResult.total });
      await load();
      if (finalResult.failed === 0) {
        showToast('success', '一键刷新完成', `${finalResult.total} 个账号已全部刷新成功`);
        return;
      }
      const failedNames = finalResult.failures.slice(0, 3).map((failure) => `“${failure.name || failure.id}”`).join('、');
      const remaining = finalResult.failures.length > 3 ? `等 ${finalResult.failures.length} 个账号` : '';
      const firstError = finalResult.failures[0]?.error || '未知错误';
      showToast('error', '一键刷新部分失败', `${finalResult.succeeded} 个成功，${finalResult.failed} 个失败；${failedNames}${remaining}：${firstError}`);
    } catch (reason) {
      showToast('error', '一键刷新失败', errorMessage(reason, '请稍后重试'));
    } finally {
      setBusy('');
      setRefreshProgress(null);
    }
  };

  const toggleAccount = async (account: Account) => {
    setBusy(`toggle:${account.id}`);
    try {
      await apiFetch(`/api/accounts/${account.id}`, jsonRequest('PATCH', { enabled: !account.enabled }));
      await load();
      showToast('success', account.enabled ? '账号已暂停' : '账号已恢复', `“${account.name}”调度状态已更新`);
    } catch (requestError) {
      showToast('error', account.enabled ? '暂停账号失败' : '恢复账号失败', errorMessage(requestError, '请稍后重试'));
    } finally {
      setBusy('');
    }
  };

  const removeAccount = async () => {
    if (!deleting) return;
    const accountName = deleting.name;
    setBusy(`delete:${deleting.id}`);
    try {
      await apiFetch(`/api/accounts/${deleting.id}`, { method: 'DELETE' });
      deleteModal.onClose();
      setDeleting(null);
      await load();
      showToast('success', '账号已删除', `“${accountName}”已从路由中移除`);
    } catch (requestError) {
      showToast('error', '删除账号失败', errorMessage(requestError, '请稍后重试'));
    } finally {
      setBusy('');
    }
  };

  const removeInactiveAccounts = async () => {
    if (!cleanupPaused && !cleanupError) return;
    setBusy('delete:inactive');
    const params = new URLSearchParams();
    if (cleanupPaused) params.set('paused', '1');
    if (cleanupError) params.set('error', '1');
    setRefreshProgress({ label: '正在清除异常账号', detail: '正在清理已选中的账号及其设备容器', current: 0, total: 1 });
    try {
      const result = await apiFetch<{ deleted: number }>(`/api/accounts/cleanup?${params.toString()}`, { method: 'DELETE' });
      setRefreshProgress({ label: '正在清除异常账号', detail: `已删除 ${result.deleted} 个账号，正在刷新列表`, current: 1, total: 1 });
      cleanupModal.onClose();
      await Promise.all([load(), loadPool()]);
      showToast('success', '异常账号已清除', `已删除 ${result.deleted} 个账号`);
    } catch (requestError) {
      showToast('error', '清除异常账号失败', errorMessage(requestError, '请稍后重试'));
    } finally {
      setBusy('');
      setRefreshProgress(null);
    }
  };

  const openDetail = (account: Account) => {
    setDetailAccount(account);
    detailModal.onOpen();
  };

  const activeCount = accounts.filter((account) => account.enabled && account.status === 'active').length;
  const bannedCount = accounts.filter(accountIsBanned).length;
  const pausedCount = Math.max(0, accounts.length - activeCount - bannedCount);
  const pausedAccounts = accounts.filter((account) => accountStatusKey(account) === 'paused');
  const errorAccounts = accounts.filter((account) => {
    const status = accountStatusKey(account);
    return status === 'error' || status === 'banned';
  });
  const inactiveCount = pausedAccounts.length + errorAccounts.length;
  const onlineDeviceAccountCount = accounts.filter((account) => connectedDevices(account).length > 0).length;
  const modelCount = new Set(accounts.flatMap((account) => account.models.map((model) => model.id))).size;
  const batchBusy = busy === 'sync:all' || busy === 'delete:inactive';
  const runningJob = jobs.find((job) => job.status === 'running') || null;
  const jobRunning = Boolean(runningJob);
  const poolRunning = poolContainers.filter((container) => container.running).length;

  return (
    <PageShell title="账号管理" description="Capy 网页版登录态、设备配对与模型同步" action={{ label: '导入登录态', icon: Plus, onPress: openLoginImport }}>
      {error ? <div className="flex items-start gap-2 rounded-md border border-red-200 bg-red-50 px-4 py-3 text-sm text-red-700" role="alert"><AlertCircle className="mt-0.5 shrink-0" size={16} />{error}</div> : null}
      {refreshProgress ? (
        <section aria-live="polite" className="rounded-lg border border-blue-200 bg-blue-50 px-4 py-3" role="status">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2 text-sm font-medium text-blue-900">
              <span className="h-4 w-4 animate-spin rounded-full border-2 border-blue-200 border-t-blue-600" />
              <span>{refreshProgress.label}</span>
              {refreshProgress.detail ? <span className="font-normal text-blue-700">· {refreshProgress.detail}</span> : null}
            </div>
            <span className="text-xs font-medium tabular-nums text-blue-700">{refreshProgress.current}/{refreshProgress.total}</span>
          </div>
          <div className="mt-2 h-1.5 overflow-hidden rounded-full bg-blue-100">
            <div className="h-full rounded-full bg-blue-600 transition-all duration-300" style={{ width: `${Math.round((refreshProgress.current / Math.max(1, refreshProgress.total)) * 100)}%` }} />
          </div>
        </section>
      ) : null}

      <section className="flex flex-col gap-4 rounded-lg border border-amber-200 bg-amber-50/70 px-5 py-4 sm:flex-row sm:items-center sm:justify-between">
        <div className="flex items-start gap-3"><FileWarning className="mt-0.5 shrink-0 text-amber-600" size={18} /><div><p className="text-sm font-medium text-amber-900">手动导入登录态</p><p className="mt-1 text-xs leading-5 text-amber-800">在浏览器登录 capy.ai 后，从开发者工具复制名为 <code className="rounded bg-amber-100 px-1 font-mono">__client</code> 的 Cookie 即可导入。执行任务前需用同一账号登录 Capy 客户端并配对本地设备；导出文件包含登录态，请像密码一样保管。</p></div></div>
        <div className="flex shrink-0 flex-wrap gap-2">
          <input ref={importInput} accept=".json,application/json" aria-label="选择凭据文件" className="hidden" multiple type="file" onChange={(event) => void importCredentials(event)} />
          <Button isDisabled={Boolean(busy) || loading} isLoading={busy === 'export'} radius="sm" size="sm" startContent={busy === 'export' ? null : <Download size={15} />} variant="bordered" onPress={() => void exportCredentials()}>导出凭据</Button>
          <Button color="primary" isDisabled={Boolean(busy) || loading} isLoading={busy === 'import'} radius="sm" size="sm" startContent={busy === 'import' ? null : <Upload size={15} />} onPress={() => importInput.current?.click()}>导入凭据（可多选）</Button>
        </div>
      </section>

      <section className="overflow-hidden rounded-lg border border-zinc-200 bg-white">
        <div className="flex flex-col gap-3 p-4 lg:flex-row lg:items-center lg:justify-between lg:p-5">
          <div className="flex items-start gap-3">
            <span className="flex h-9 w-9 shrink-0 items-center justify-center rounded-lg bg-sky-50 text-sky-700"><UserPlus size={18} /></span>
            <div>
              <h2 className="text-sm font-semibold text-zinc-900">批量导入账号</h2>
              <p className="mt-0.5 text-xs leading-5 text-zinc-500">批量导入邮箱和密码并自动登录同步；任务结果保存在后台，可在任务列表中查看或下载。</p>
            </div>
          </div>
          <div className="flex shrink-0 flex-wrap gap-2">
            <Tooltip content="自动注册功能暂未开放，后续接入"><span><Button isDisabled radius="sm" size="sm" startContent={<UserPlus size={15} />} variant="flat">自动注册（占位）</Button></span></Tooltip>
            <Button color="primary" isDisabled={loading || jobRunning || Boolean(busy)} isLoading={busy === 'import-credentials-job'} radius="sm" size="sm" startContent={busy === 'import-credentials-job' ? null : <KeyRound size={15} />} onPress={openCredentialImport}>批量导入邮箱密码</Button>
          </div>
        </div>
        {runningJob ? (
          <div className="border-t border-zinc-100 px-4 py-3 sm:px-5">
            <div className="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
              <div className="flex flex-wrap items-center gap-2 text-sm">
                <span className="font-medium text-zinc-900">{jobTypeLabel[runningJob.type] || runningJob.type}</span>
                <Chip color="primary" radius="sm" size="sm" variant="flat">进行中</Chip>
                <span className="text-xs text-zinc-500">{runningJob.completed}/{runningJob.total} · 成功 {runningJob.succeeded} · 失败 {runningJob.failed}</span>
              </div>
              <Button radius="sm" size="sm" variant="bordered" onPress={() => openJobDetail(runningJob)}>查看进度</Button>
            </div>
            <div className="mt-2 h-1.5 overflow-hidden rounded-full bg-zinc-100"><div className="h-full rounded-full bg-blue-500 transition-all" style={{ width: `${Math.round((runningJob.completed / Math.max(1, runningJob.total)) * 100)}%` }} /></div>
          </div>
        ) : null}
        {jobs.length > 0 ? (
          <div className="border-t border-zinc-100">
            <div className="flex items-center justify-between gap-3 px-4 py-3 sm:px-5">
              <p className="text-xs text-zinc-500">任务记录 {jobs.length} 条 · 列表默认收起，明文密码仅在详情或下载文件中显示</p>
              <Button radius="sm" size="sm" variant="bordered" onPress={() => setJobsOpen((value) => !value)}>{jobsOpen ? '收起列表' : '展开列表'}</Button>
            </div>
            {jobsOpen ? (
              <div className="max-h-80 divide-y divide-zinc-100 overflow-auto border-t border-zinc-100">
                {jobs.slice(0, 30).map((job) => {
                  const meta = jobStatusMeta[job.status] || jobStatusMeta.failed;
                  return (
                    <div key={job.id} className="flex flex-col gap-2 px-4 py-3 sm:flex-row sm:items-center sm:justify-between sm:px-5">
                      <div className="flex flex-wrap items-center gap-2 text-sm">
                        <span className="font-medium text-zinc-800">{jobTypeLabel[job.type] || job.type}</span>
                        <Chip color={meta.color} radius="sm" size="sm" variant="flat">{meta.label}</Chip>
                        <span className="text-xs text-zinc-500">{job.completed}/{job.total} · 成功 {job.succeeded} · 失败 {job.failed}</span>
                        <span className="text-xs text-zinc-400">{formatDateTime(job.created_at)}</span>
                      </div>
                      <div className="flex flex-wrap gap-1">
                        <Button radius="sm" size="sm" variant="light" onPress={() => openJobDetail(job)}>查看</Button>
                        <Button isDisabled={job.items.length === 0} radius="sm" size="sm" variant="light" onPress={() => downloadJobJSON(job)}>JSON</Button>
                        <Button isDisabled={job.items.length === 0} radius="sm" size="sm" variant="light" onPress={() => downloadJobCSV(job)}>CSV</Button>
                      </div>
                    </div>
                  );
                })}
              </div>
            ) : null}
          </div>
        ) : !runningJob ? (
          <div className="border-t border-zinc-100 px-4 py-4 text-sm text-zinc-500 sm:px-5">尚无批量导入任务。</div>
        ) : null}
      </section>

      <section className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-6">
        <div className="rounded-lg border border-zinc-200 bg-white px-5 py-4"><p className="text-xs text-zinc-500">总账号</p><p className="mt-1 text-xl font-semibold text-zinc-900">{accounts.length}</p><p className="mt-1 text-[11px] text-zinc-400">可调用 + 已封禁 + 已暂停/异常</p></div>
        <div className="rounded-lg border border-zinc-200 bg-white px-5 py-4"><p className="text-xs text-zinc-500">可调用账号</p><p className="mt-1 text-xl font-semibold text-emerald-600">{activeCount}</p><p className="mt-1 text-[11px] text-zinc-400">已启用且状态正常</p></div>
        <div className="rounded-lg border border-zinc-200 bg-white px-5 py-4"><p className="text-xs text-zinc-500">已封禁账号</p><p className="mt-1 text-xl font-semibold text-red-600">{bannedCount}</p><p className="mt-1 text-[11px] text-zinc-400">封禁或账号被停用</p></div>
        <div className="rounded-lg border border-zinc-200 bg-white px-5 py-4"><p className="text-xs text-zinc-500">已暂停/异常</p><p className="mt-1 text-xl font-semibold text-amber-600">{pausedCount}</p><p className="mt-1 text-[11px] text-zinc-400">暂停、异常或未启用</p></div>
        <div className="rounded-lg border border-zinc-200 bg-white px-5 py-4"><p className="text-xs text-zinc-500">在线设备账号</p><p className="mt-1 text-xl font-semibold text-blue-600">{onlineDeviceAccountCount}</p><p className="mt-1 text-[11px] text-zinc-400">至少一个设备在线</p></div>
        <div className="rounded-lg border border-zinc-200 bg-white px-5 py-4"><p className="text-xs text-zinc-500">可用模型</p><p className="mt-1 text-xl font-semibold text-zinc-900">{modelCount}</p><p className="mt-1 text-[11px] text-zinc-400">账号已同步模型去重</p></div>
      </section>

      <section className="overflow-hidden rounded-lg border border-zinc-200 bg-white">
        <div className="flex flex-col gap-3 border-b border-zinc-100 p-4 lg:flex-row lg:items-center lg:justify-between">
          <div className="flex items-start gap-3">
            <span className="flex h-9 w-9 shrink-0 items-center justify-center rounded-lg bg-indigo-50 text-indigo-700"><RefreshCw size={18} /></span>
            <div>
              <h2 className="text-sm font-semibold text-zinc-900">自动设备池</h2>
              <p className="mt-0.5 text-xs leading-5 text-zinc-500">自动启动设备容器为账号上线设备；账号被封禁时自动移除容器并切换下一个账号。</p>
            </div>
          </div>
          <div className="flex shrink-0 flex-wrap items-center gap-2">
            <Chip color={devicePool?.enabled ? (devicePool.error ? 'warning' : 'success') : 'default'} radius="sm" size="sm" variant="flat">{devicePool?.enabled ? (devicePool.error ? 'Docker 不可用' : `运行中 ${poolRunning}/${devicePool.size}`) : '已关闭'}</Chip>
            <Button isDisabled={loading || poolBusy || !devicePool?.enabled} isLoading={poolBusy} radius="sm" size="sm" startContent={poolBusy ? null : <RefreshCw size={14} />} variant="bordered" onPress={() => void reconcileDevicePool()}>刷新设备池</Button>
          </div>
        </div>
        {devicePool ? (
          <div className="space-y-3 p-4 sm:p-5">
            {devicePool.error ? <div className="rounded-md border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-800">{devicePool.error}</div> : null}
            <div className="flex flex-wrap gap-x-6 gap-y-1 text-xs text-zinc-500">
              <span>目标设备：{devicePool.size}</span>
              <span>已运行：{poolRunning}</span>
              <span>可上线账号：{devicePool.eligible_accounts}</span>
              <span>镜像：<code className="font-mono text-zinc-600">{devicePool.image}</code></span>
            </div>
            {poolContainers.length > 0 ? (
              <div className="grid gap-2 sm:grid-cols-2 xl:grid-cols-3">
                {poolContainers.map((container) => (
                  <div key={container.container_id} className="flex items-center justify-between gap-3 rounded-md border border-zinc-200 bg-zinc-50 px-3 py-2.5">
                    <div className="min-w-0">
                      <p className="truncate text-xs font-medium text-zinc-800" title={container.email || container.account_id}>{container.email || container.account_name || container.account_id}</p>
                      <p className="mt-0.5 truncate font-mono text-[11px] text-zinc-400" title={container.name}>{container.name}</p>
                    </div>
                    <Chip color={container.running ? 'success' : 'default'} radius="sm" size="sm" variant="flat">{container.running ? '在线' : container.state === 'restarting' ? '重启中' : '离线'}</Chip>
                  </div>
                ))}
              </div>
            ) : <p className="text-xs text-zinc-400">{devicePool.enabled ? '尚未启动设备容器；请确认账号已保存登录密码并挂载 Docker Socket。' : '自动设备池已关闭，可在系统设置中开启。'}</p>}
          </div>
        ) : null}
      </section>

      <section className="overflow-hidden rounded-lg border border-zinc-200 bg-white">
        <div className="flex flex-col gap-3 border-b border-zinc-100 p-4 lg:flex-row lg:items-center lg:justify-between">
          <div className="flex flex-col gap-3 sm:flex-row">
            <Input aria-label="搜索账号" className="w-full sm:w-80" classNames={{ inputWrapper: 'h-10 rounded-md border border-zinc-200 bg-white shadow-none' }} placeholder="搜索名称、邮箱、备注、组织或账号 ID" radius="sm" startContent={<Search size={16} className="text-zinc-400" />} value={query} variant="bordered" onValueChange={(value) => { setQuery(value); setPage(1); }} />
            <select aria-label="筛选账号状态" className="h-10 min-w-32 rounded-md border border-zinc-200 bg-white px-3 text-sm text-zinc-700 outline-none transition focus:border-blue-500 focus:ring-2 focus:ring-blue-500/20" value={statusFilter} onChange={(event) => { setStatusFilter(event.target.value as Account['status'] | ''); setPage(1); }}>
              <option value="">全部状态</option>
              <option value="active">正常</option>
              <option value="paused">已暂停</option>
              <option value="error">异常</option>
              <option value="banned">已封禁</option>
              <option value="syncing">同步中</option>
            </select>
          </div>
          <div className="grid grid-cols-2 gap-2 sm:flex">
            <Button className="col-span-2 sm:col-auto" color="danger" isDisabled={loading || inactiveCount === 0 || (Boolean(busy) && busy !== 'delete:inactive')} isLoading={busy === 'delete:inactive'} radius="sm" startContent={busy === 'delete:inactive' ? null : <Trash2 size={16} />} variant="flat" onPress={() => { setCleanupPaused(true); setCleanupError(true); cleanupModal.onOpen(); }}>一键清除异常账号{inactiveCount > 0 ? ` (${inactiveCount})` : ''}</Button>
            <Button className="col-span-2 sm:col-auto" isDisabled={loading || accounts.length === 0 || (Boolean(busy) && busy !== 'sync:all')} isLoading={busy === 'sync:all'} radius="sm" startContent={busy === 'sync:all' ? null : <RefreshCw size={16} />} variant="bordered" onPress={() => void runBatchSync()}>一键刷新</Button>
          </div>
        </div>
        {loading ? <div className="space-y-3 p-5">{Array.from({ length: 4 }).map((_, index) => <Skeleton key={index} className="h-14 w-full rounded-md" />)}</div> : (
          <div className="overflow-x-auto">
            <Table aria-label="Capy 账号列表" removeWrapper classNames={{ th: 'bg-zinc-50 text-xs text-zinc-500', td: 'py-4 text-sm' }}>
              <TableHeader>
                <TableColumn>账号</TableColumn>
                <TableColumn>组织与设备</TableColumn>
                <TableColumn>状态</TableColumn>
                <TableColumn>当前并发</TableColumn>
                <TableColumn>模型</TableColumn>
                <TableColumn>代理用量</TableColumn>
                <TableColumn>添加时间</TableColumn>
                <TableColumn>最近同步</TableColumn>
                <TableColumn align="end">操作</TableColumn>
              </TableHeader>
              <TableBody items={paginated} emptyContent={<EmptyState icon={Users} title={accounts.length === 0 ? '尚未导入账号' : '没有匹配账号'} description={accounts.length === 0 ? '点击“导入登录态”并粘贴 Capy 的 __client cookie' : '请调整搜索条件或账号状态筛选'} />}>
                {(account) => {
                  const status = statusMeta[accountStatusKey(account)] || statusMeta.error;
                  const devices = connectedDevices(account);
                  const banned = accountIsBanned(account);
                  return (
                    <TableRow key={account.id}>
                      <TableCell>
                        <div className="flex min-w-52 items-center gap-3">
                          {account.user.avatar_url ? <img alt="" className="h-8 w-8 rounded-full bg-zinc-100 object-cover" src={account.user.avatar_url} /> : <span className="flex h-8 w-8 items-center justify-center rounded-full bg-zinc-100 text-xs font-semibold text-zinc-600">{accountDisplayName(account).slice(0, 2).toUpperCase()}</span>}
                          <div className="min-w-0">
                            <p className="font-medium text-zinc-900">{accountDisplayName(account)}</p>
                            <p className="mt-0.5 text-xs text-zinc-400">{account.user.email || account.user.username || account.id}</p>
                            {account.note ? <p className="mt-1 max-w-64 truncate text-xs text-zinc-500" title={account.note}>{account.note}</p> : null}
                          </div>
                        </div>
                      </TableCell>
                      <TableCell>
                        <div className="min-w-40">
                          <p className="truncate font-mono text-xs text-zinc-600" title={account.org_id}>{account.org_id || '未同步组织'}</p>
                          <p className="mt-1 text-xs text-zinc-400">{devices.length > 0 ? `${devices.length} 台在线 · ${devices[0].name}` : '无在线设备'}</p>
                        </div>
                      </TableCell>
                      <TableCell>
                        <div className="min-w-32">
                          <Tooltip content={account.last_error || status.label}><Chip color={status.color} radius="sm" size="sm" variant="flat">{status.label}</Chip></Tooltip>
                          {account.last_error ? <p className="mt-1 max-w-44 truncate text-[11px] text-zinc-400" title={account.last_error}>{account.last_error}</p> : null}
                        </div>
                      </TableCell>
                      <TableCell>
                        <div className="min-w-20">
                          <p className="font-medium text-zinc-800">{account.active_requests ?? 0} / {account.concurrency_limit ?? 0}</p>
                          <p className="mt-0.5 text-xs text-zinc-400">进行中 / 上限</p>
                        </div>
                      </TableCell>
                      <TableCell><span className="font-medium text-zinc-700">{account.models.length}</span></TableCell>
                      <TableCell>
                        <div>
                          <p className="font-medium text-zinc-800">{formatTokens(account.input_tokens + account.output_tokens)}</p>
                          <p className="mt-0.5 text-xs text-zinc-400">{account.request_count.toLocaleString()} 次请求</p>
                        </div>
                      </TableCell>
                      <TableCell><span className="whitespace-nowrap text-zinc-500">{formatDateTime(account.created_at)}</span></TableCell>
                      <TableCell><span className="whitespace-nowrap text-zinc-500">{formatDateTime(account.last_sync_at)}</span></TableCell>
                      <TableCell>
                        <div className="flex min-w-56 justify-end gap-1">
                          <Tooltip content="查看详情"><Button isIconOnly aria-label="查看账号详情" isDisabled={batchBusy} radius="sm" size="sm" variant="light" onPress={() => openDetail(account)}><Eye size={16} /></Button></Tooltip>
                          <Tooltip content="编辑账号"><Button isIconOnly aria-label="编辑账号" isDisabled={batchBusy} isLoading={busy === `edit:${account.id}`} radius="sm" size="sm" variant="light" onPress={() => openEdit(account)}><Pencil size={16} /></Button></Tooltip>
                          <Tooltip content="刷新状态、设备与模型"><Button isIconOnly aria-label="刷新账号" isDisabled={batchBusy || Boolean(busy)} isLoading={busy === `sync:${account.id}`} radius="sm" size="sm" variant="light" onPress={() => void syncAccount(account)}><RefreshCw size={16} /></Button></Tooltip>
                          <Tooltip content={banned ? '账号已被封禁' : account.enabled ? '暂停调度' : '恢复调度'}><Button isIconOnly aria-label={banned ? '账号已被封禁' : account.enabled ? '暂停账号' : '恢复账号'} isDisabled={batchBusy || banned} isLoading={busy === `toggle:${account.id}`} radius="sm" size="sm" variant="light" onPress={() => void toggleAccount(account)}>{account.enabled ? <Pause size={16} /> : <Play size={16} />}</Button></Tooltip>
                          <Tooltip content="导出此账号凭据"><Button isIconOnly aria-label="导出此账号凭据" isDisabled={Boolean(busy)} isLoading={busy === `export:${account.id}`} radius="sm" size="sm" variant="light" onPress={() => void exportCredentials(account)}><Download size={16} /></Button></Tooltip>
                          <Tooltip color="danger" content="删除账号"><Button isIconOnly aria-label="删除账号" color="danger" isDisabled={batchBusy} radius="sm" size="sm" variant="light" onPress={() => { setDeleting(account); deleteModal.onOpen(); }}><Trash2 size={16} /></Button></Tooltip>
                        </div>
                      </TableCell>
                    </TableRow>
                  );
                }}
              </TableBody>
            </Table>
          </div>
        )}
        <div className="flex min-h-16 flex-col items-center justify-between gap-3 border-t border-zinc-100 px-4 py-3 text-xs text-zinc-500 sm:flex-row">
          <div className="flex items-center gap-3"><span>共 {filtered.length} 个账号 · 第 {filtered.length ? page : 0} / {filtered.length ? totalPages : 0} 页</span><label className="flex items-center gap-2"><span>每页</span><select aria-label="每页显示账号数量" className="h-8 rounded-md border border-zinc-200 bg-white px-2 text-xs text-zinc-700 outline-none transition focus:border-blue-500 focus:ring-2 focus:ring-blue-500/20" value={pageSize} onChange={(event) => { setPageSize(Number(event.target.value)); setPage(1); }}><option value={10}>10</option><option value={20}>20</option><option value={50}>50</option><option value={100}>100</option></select><span>项</span></label></div>
          <Pagination aria-label="账号列表分页" isCompact showControls page={page} total={totalPages} onChange={setPage} />
        </div>
      </section>

      <Modal isOpen={credentialImportModal.isOpen} isDismissable={busy !== 'import-credentials-job'} radius="sm" size="lg" onOpenChange={credentialImportModal.onOpenChange}>
        <ModalContent>{(onClose) => <>
          <ModalHeader>批量导入邮箱密码</ModalHeader>
          <ModalBody>
            <div className="space-y-4">
              <div className="rounded-md border border-blue-200 bg-blue-50 p-4 text-xs leading-5 text-blue-800">
                <p className="font-medium">每行一个账号</p>
                <p className="mt-1">支持 <code className="rounded bg-blue-100 px-1 font-mono">邮箱,密码</code>、<code className="rounded bg-blue-100 px-1 font-mono">邮箱----密码</code>、<code className="rounded bg-blue-100 px-1 font-mono">邮箱|密码</code> 或空格分隔；通过 Clerk 密码登录并导入登录态。也可以从 .txt / .csv / .json 文件读取。</p>
              </div>
              <div className="flex items-center justify-between gap-3">
                <span className="text-sm font-medium text-zinc-800">邮箱和密码</span>
                <input ref={credentialFileInput} accept=".txt,.csv,.json,text/plain,text/csv,application/json" aria-label="选择邮箱密码文件" className="hidden" type="file" onChange={(event) => void handleCredentialFile(event)} />
                <Button isDisabled={busy === 'import-credentials-job'} radius="sm" size="sm" startContent={<Upload size={14} />} variant="bordered" onPress={() => credentialFileInput.current?.click()}>选择文件</Button>
              </div>
              <Textarea aria-label="邮箱和密码列表" minRows={7} placeholder={'example1@mail.qlu.edu.kg,CapyPass123!\nexample2@mail.qlu.edu.kg----CapyPass456!'} radius="sm" value={credentialLines} onValueChange={setCredentialLines} />
              <Input label="备注（可选）" labelPlacement="outside" placeholder="为导入的账号添加统一备注" radius="sm" value={credentialNote} onValueChange={setCredentialNote} />
            </div>
          </ModalBody>
          <ModalFooter>
            <Button isDisabled={busy === 'import-credentials-job'} radius="sm" variant="light" onPress={onClose}>取消</Button>
            <Button color="primary" isLoading={busy === 'import-credentials-job'} radius="sm" onPress={() => void startCredentialImport()}>开始导入</Button>
          </ModalFooter>
        </>}</ModalContent>
      </Modal>

      <Modal isOpen={loginModal.isOpen} radius="sm" size="lg" onOpenChange={loginModal.onOpenChange}>
        <ModalContent>{(onClose) => <>
          <ModalHeader>导入 Capy 登录态</ModalHeader>
          <ModalBody>
            <div className="space-y-4">
              <div className="rounded-md border border-blue-200 bg-blue-50 p-4 text-xs leading-5 text-blue-800">
                <p className="font-medium">如何获取 __client cookie</p>
                <ol className="mt-2 list-decimal space-y-1 pl-4">
                  <li>在浏览器打开 <a className="underline" href="https://capy.ai/new" rel="noreferrer" target="_blank">https://capy.ai/new</a> 并完成登录。</li>
                  <li>打开开发者工具 → Application（应用）→ Cookies → https://capy.ai。</li>
                  <li>找到名为 <code className="rounded bg-blue-100 px-1 font-mono">__client</code> 的 Cookie，复制其完整值并粘贴到下方。</li>
                  <li>如需在网页版执行任务，请用同一账号登录 Capy 客户端并配对本地设备。</li>
                </ol>
              </div>
              <Input label="账号名称（可选）" labelPlacement="outside" placeholder="留空则使用 Capy 账号名称" radius="sm" value={loginName} onValueChange={setLoginName} />
              <Textarea isRequired label="__client cookie" labelPlacement="outside" minRows={4} placeholder="粘贴 __client 的完整值" radius="sm" value={loginCookie} onValueChange={setLoginCookie} />
              <Input label="Session ID（可选）" labelPlacement="outside" placeholder="留空则自动选择活跃会话" radius="sm" value={loginSessionID} onValueChange={setLoginSessionID} />
              <Textarea label="备注（可选）" labelPlacement="outside" minRows={2} placeholder="添加账号用途、归属等备注" radius="sm" value={loginNote} onValueChange={setLoginNote} />
            </div>
          </ModalBody>
          <ModalFooter>
            <Button radius="sm" variant="light" onPress={onClose}>取消</Button>
            <Button color="primary" isLoading={busy === 'import-login'} radius="sm" onPress={() => void importLogin()}>验证并导入</Button>
          </ModalFooter>
        </>}</ModalContent>
      </Modal>

      <Modal isOpen={editModal.isOpen} radius="sm" size="lg" onOpenChange={editModal.onOpenChange}>
        <ModalContent>{(onClose) => <>
          <ModalHeader>编辑账号</ModalHeader>
          <ModalBody>
            <div className="space-y-5">
              <Input isRequired label="账号名称" labelPlacement="outside" radius="sm" value={editName} onValueChange={setEditName} />
              <Textarea label="备注" labelPlacement="outside" minRows={3} placeholder="添加账号用途、归属等备注" radius="sm" value={editNote} onValueChange={setEditNote} />
            </div>
          </ModalBody>
          <ModalFooter>
            <Button radius="sm" variant="light" onPress={onClose}>取消</Button>
            <Button color="primary" isLoading={busy === `edit:${editing?.id}`} radius="sm" onPress={() => void saveAccount()}>保存</Button>
          </ModalFooter>
        </>}</ModalContent>
      </Modal>

      <Modal isOpen={detailModal.isOpen} radius="sm" scrollBehavior="inside" size="4xl" onOpenChange={detailModal.onOpenChange}>
        <ModalContent>{(onClose) => <>
          <ModalHeader>{detailAccount ? `“${accountDisplayName(detailAccount)}”详情` : '账号详情'}</ModalHeader>
          <ModalBody>
            {detailAccount ? (
              <div className="space-y-6">
                <dl className="grid gap-4 border-b border-zinc-100 pb-5 sm:grid-cols-3">
                  <div><dt className="text-xs text-zinc-400">邮箱</dt><dd className="mt-1 break-all text-sm font-medium text-zinc-800">{detailAccount.user.email || '—'}</dd></div>
                  <div><dt className="text-xs text-zinc-400">Capy 用户 ID</dt><dd className="mt-1 break-all font-mono text-xs text-zinc-600">{detailAccount.user.id || '—'}</dd></div>
                  <div><dt className="text-xs text-zinc-400">组织 ID</dt><dd className="mt-1 break-all font-mono text-xs text-zinc-600">{detailAccount.org_id || '—'}</dd></div>
                  <div><dt className="text-xs text-zinc-400">账号状态</dt><dd className="mt-1"><Chip color={(statusMeta[accountStatusKey(detailAccount)] || statusMeta.error).color} radius="sm" size="sm" variant="flat">{(statusMeta[accountStatusKey(detailAccount)] || statusMeta.error).label}</Chip></dd></div>
                  <div><dt className="text-xs text-zinc-400">当前并发</dt><dd className="mt-1 text-sm text-zinc-600">{detailAccount.active_requests ?? 0} / {detailAccount.concurrency_limit ?? 0}</dd></div>
                  <div><dt className="text-xs text-zinc-400">添加时间</dt><dd className="mt-1 text-sm text-zinc-600">{formatDateTime(detailAccount.created_at)}</dd></div>
                  <div><dt className="text-xs text-zinc-400">最近同步</dt><dd className="mt-1 text-sm text-zinc-600">{formatDateTime(detailAccount.last_sync_at)}</dd></div>
                  <div><dt className="text-xs text-zinc-400">最近错误</dt><dd className="mt-1 break-words text-sm text-zinc-600">{detailAccount.last_error || '—'}</dd></div>
                </dl>
                <section>
                  <h3 className="mb-3 text-sm font-semibold text-zinc-900">已配对设备</h3>
                  {detailAccount.devices.length > 0 ? (
                    <div className="overflow-hidden rounded-md border border-zinc-200">
                      <Table aria-label="已配对设备" removeWrapper classNames={{ th: 'bg-zinc-50 text-xs text-zinc-500', td: 'py-3 text-sm' }}>
                        <TableHeader><TableColumn>名称</TableColumn><TableColumn>设备 ID</TableColumn><TableColumn>系统</TableColumn><TableColumn>状态</TableColumn><TableColumn>最近连接</TableColumn></TableHeader>
                        <TableBody items={detailAccount.devices}>
                          {(device) => (
                            <TableRow key={device.id}>
                              <TableCell><span className="font-medium text-zinc-800">{device.name || '未命名设备'}</span></TableCell>
                              <TableCell><code className="font-mono text-xs text-zinc-600">{device.id}</code></TableCell>
                              <TableCell><span className="text-xs text-zinc-500">{[device.os, device.arch].filter(Boolean).join(' / ') || '—'}</span></TableCell>
                              <TableCell><Chip color={device.connected ? 'success' : 'default'} radius="sm" size="sm" variant="flat">{device.connected ? '在线' : '离线'}</Chip></TableCell>
                              <TableCell><span className="whitespace-nowrap text-xs text-zinc-500">{formatDateTime(device.last_connected_at)}</span></TableCell>
                            </TableRow>
                          )}
                        </TableBody>
                      </Table>
                    </div>
                  ) : <p className="text-sm text-zinc-500">尚未同步到设备。可在系统设置中开启自动设备池，或登录 Capy 客户端配对设备后点击刷新。</p>}
                </section>
                <section>
                  <h3 className="mb-3 text-sm font-semibold text-zinc-900">可用模型（{detailAccount.models.length}）</h3>
                  {detailAccount.models.length > 0 ? (
                    <div className="flex max-h-72 flex-wrap gap-2 overflow-auto rounded-md border border-zinc-200 p-3">
                      {detailAccount.models.map((model) => (
                        <Chip key={model.id} color={model.unavailable ? 'default' : modelIsFree(model) ? 'success' : 'primary'} radius="sm" size="sm" variant="flat">
                          {model.name || model.id}{model.ads ? ' · Ads' : modelIsFree(model) ? ' · 免费' : ''}{model.unavailable ? ` · ${model.unavailable}` : ''}
                        </Chip>
                      ))}
                    </div>
                  ) : <p className="text-sm text-zinc-500">暂无模型数据。</p>}
                </section>
              </div>
            ) : null}
          </ModalBody>
          <ModalFooter><Button radius="sm" variant="light" onPress={onClose}>关闭</Button></ModalFooter>
        </>}</ModalContent>
      </Modal>

      <Modal isOpen={jobDetailModal.isOpen} radius="sm" scrollBehavior="inside" size="4xl" onOpenChange={jobDetailModal.onOpenChange}>
        <ModalContent>{(onClose) => <>
          <ModalHeader>{detailJob ? `${jobTypeLabel[detailJob.type] || detailJob.type} · 任务详情` : '任务详情'}</ModalHeader>
          <ModalBody>
            {detailJob ? (
              <div className="space-y-4">
                <div className="flex flex-wrap items-center gap-2">
                  <Chip color={(jobStatusMeta[detailJob.status] || jobStatusMeta.failed).color} radius="sm" size="sm" variant="flat">{(jobStatusMeta[detailJob.status] || jobStatusMeta.failed).label}</Chip>
                  <span className="text-xs text-zinc-500">{detailJob.completed}/{detailJob.total} · 成功 {detailJob.succeeded} · 失败 {detailJob.failed}</span>
                  <span className="text-xs text-zinc-400">开始于 {formatDateTime(detailJob.created_at)}{detailJob.finished_at ? ` · 完成于 ${formatDateTime(detailJob.finished_at)}` : ''}</span>
                </div>
                {detailJob.error ? <p className="text-xs text-red-600">{detailJob.error}</p> : null}
                <div className="overflow-x-auto rounded-md border border-zinc-200">
                  <Table aria-label="账号任务明细" removeWrapper classNames={{ th: 'bg-zinc-50 text-xs text-zinc-500', td: 'py-2.5 text-xs' }}>
                    <TableHeader><TableColumn>邮箱</TableColumn><TableColumn>明文密码</TableColumn><TableColumn>状态</TableColumn><TableColumn>结果</TableColumn></TableHeader>
                    <TableBody items={detailJob.items}>
                      {(item) => {
                        const itemStatus = jobItemStatusMeta[item.status] || jobItemStatusMeta.failed;
                        return (
                          <TableRow key={item.email}>
                            <TableCell><span className="font-medium text-zinc-800">{item.email}</span>{item.note ? <p className="mt-0.5 max-w-48 truncate text-[11px] text-zinc-400" title={item.note}>{item.note}</p> : null}</TableCell>
                            <TableCell><code className="whitespace-nowrap font-mono text-xs text-zinc-700">{item.password || '—'}</code></TableCell>
                            <TableCell><Chip color={itemStatus.color} radius="sm" size="sm" variant="flat">{itemStatus.label}</Chip></TableCell>
                            <TableCell><div className="min-w-40 text-zinc-500">{item.status === 'completed' ? `${item.account_id || ''}${item.models ? ` · ${item.models} 模型` : ''}${item.devices ? ` · ${item.devices} 设备` : ''}` : item.error || '—'}</div></TableCell>
                          </TableRow>
                        );
                      }}
                    </TableBody>
                  </Table>
                </div>
              </div>
            ) : null}
          </ModalBody>
          <ModalFooter>
            <Button isDisabled={!detailJob || detailJob.items.length === 0} radius="sm" size="sm" startContent={<Download size={14} />} variant="bordered" onPress={() => detailJob && downloadJobJSON(detailJob)}>下载 JSON</Button>
            <Button isDisabled={!detailJob || detailJob.items.length === 0} radius="sm" size="sm" startContent={<Download size={14} />} variant="bordered" onPress={() => detailJob && downloadJobCSV(detailJob)}>下载 CSV</Button>
            <Button radius="sm" variant="light" onPress={onClose}>关闭</Button>
          </ModalFooter>
        </>}</ModalContent>
      </Modal>

      <Modal isOpen={deleteModal.isOpen} radius="sm" size="sm" onOpenChange={deleteModal.onOpenChange}>
        <ModalContent>{(onClose) => <>
          <ModalHeader>删除账号</ModalHeader>
          <ModalBody><p className="text-sm leading-6 text-zinc-600">删除“{deleting?.name}”后，其 Capy 登录态和模型路由将立即移除。</p></ModalBody>
          <ModalFooter>
            <Button radius="sm" variant="light" onPress={onClose}>取消</Button>
            <Button color="danger" isLoading={busy === `delete:${deleting?.id}`} radius="sm" onPress={() => void removeAccount()}>确认删除</Button>
          </ModalFooter>
        </>}</ModalContent>
      </Modal>

      <Modal isOpen={cleanupModal.isOpen} radius="sm" size="sm" onOpenChange={cleanupModal.onOpenChange}>
        <ModalContent>{(onClose) => <>
          <ModalHeader>清除异常账号</ModalHeader>
          <ModalBody>
            <p className="text-sm leading-6 text-zinc-600">选择要清除的账号类型。将永久删除所选账号，包括其 Capy 登录态、模型路由和自动设备池中的设备容器。此操作不可撤销。</p>
            <div className="mt-4 space-y-2">
              <label className="flex cursor-pointer items-center gap-3 rounded-md border border-zinc-200 px-3 py-2.5 text-sm text-zinc-700">
                <input type="checkbox" className="h-4 w-4 accent-red-600" checked={cleanupPaused} onChange={(event) => setCleanupPaused(event.target.checked)} />
                <span className="flex-1">已暂停账号</span>
                <span className="text-xs text-zinc-400">{pausedAccounts.length} 个</span>
              </label>
              <label className="flex cursor-pointer items-center gap-3 rounded-md border border-zinc-200 px-3 py-2.5 text-sm text-zinc-700">
                <input type="checkbox" className="h-4 w-4 accent-red-600" checked={cleanupError} onChange={(event) => setCleanupError(event.target.checked)} />
                <span className="flex-1">异常账号</span>
                <span className="text-xs text-zinc-400">{errorAccounts.length} 个</span>
              </label>
            </div>
          </ModalBody>
          <ModalFooter>
            <Button radius="sm" variant="light" onPress={onClose}>取消</Button>
            <Button color="danger" isDisabled={!cleanupPaused && !cleanupError} isLoading={busy === 'delete:inactive'} radius="sm" onPress={() => void removeInactiveAccounts()}>确认清除</Button>
          </ModalFooter>
        </>}</ModalContent>
      </Modal>
    </PageShell>
  );
}
