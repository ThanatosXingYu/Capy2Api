import { useCallback, useEffect, useState, type FormEvent } from 'react';
import { AlertCircle, ArrowUpCircle, Bug, Check, ExternalLink, Github, KeyRound, Mail, Monitor, Network, RefreshCw, RotateCcw, Save, Settings2, Trash2 } from 'lucide-react';
import { Button, Chip, Input, Modal, ModalBody, ModalContent, ModalFooter, ModalHeader, Skeleton, Switch, Textarea, useDisclosure } from '@heroui/react';
import { PageShell, StatusDot } from '../components/PageShell';
import { useToast } from '../components/Toast';
import { apiFetch, type AuditCleanupResponse, type SettingsResponse, type VersionInfo, errorMessage, formatDateTime, jsonRequest } from '../api';

type SettingsForm = Pick<SettingsResponse,
  'capy_api_base_url' | 'clerk_api_base_url' | 'capy_client_id' | 'capy_client_surface' | 'capy_client_features' |
  'capy_timezone' | 'proxy_url' | 'cloud_only' | 'capy_device_id' | 'mail_api_base_url' |
  'browser_path' | 'browser_remote_url' | 'device_pool_enabled' | 'device_pool_size' | 'device_image' | 'audit_debug_enabled' |
  'system_prompt_enabled' | 'system_prompt' | 'request_timeout_seconds' | 'audit_retention_days' | 'audit_detail_retention_days'> & {
  mail_api_key: string;
};
type AuditCleanupTarget = 'records' | 'details';

const emptyForm: SettingsForm = {
  capy_api_base_url: '', clerk_api_base_url: '', capy_client_id: '', capy_client_surface: '', capy_client_features: '',
  capy_timezone: '', proxy_url: '', cloud_only: false, capy_device_id: '', mail_api_base_url: '',
  browser_path: '', browser_remote_url: '', device_pool_enabled: true, device_pool_size: 3, device_image: 'capy2api-device:latest', audit_debug_enabled: false,
  system_prompt_enabled: false, system_prompt: '', request_timeout_seconds: 120,
  audit_retention_days: 30, audit_detail_retention_days: 30, mail_api_key: '',
};

function settingsForm(response: SettingsResponse): SettingsForm {
  return {
    capy_api_base_url: response.capy_api_base_url,
    clerk_api_base_url: response.clerk_api_base_url,
    capy_client_id: response.capy_client_id,
    capy_client_surface: response.capy_client_surface,
    capy_client_features: response.capy_client_features,
    capy_timezone: response.capy_timezone,
    proxy_url: response.proxy_url,
    cloud_only: response.cloud_only,
    capy_device_id: response.capy_device_id,
    mail_api_base_url: response.mail_api_base_url,
    browser_path: response.browser_path,
    browser_remote_url: response.browser_remote_url,
    device_pool_enabled: response.device_pool_enabled,
    device_pool_size: response.device_pool_size,
    device_image: response.device_image,
    audit_debug_enabled: response.audit_debug_enabled,
    system_prompt_enabled: response.system_prompt_enabled,
    system_prompt: response.system_prompt,
    request_timeout_seconds: response.request_timeout_seconds,
    audit_retention_days: response.audit_retention_days,
    audit_detail_retention_days: response.audit_detail_retention_days,
    mail_api_key: '',
  };
}

const maxAuditRetentionDays = 36500;

function displayVersion(value?: string) {
  if (!value) return '—';
  return value === 'dev' || value.startsWith('v') ? value : `v${value}`;
}

function validAuditRetentionDays(value: number) {
  return Number.isInteger(value) && value >= 1 && value <= maxAuditRetentionDays;
}

export default function SettingsPage() {
  const [settings, setSettings] = useState<SettingsResponse | null>(null);
  const [form, setForm] = useState<SettingsForm>(emptyForm);
  const [adminPassword, setAdminPassword] = useState('');
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [versionInfo, setVersionInfo] = useState<VersionInfo | null>(null);
  const [versionLoading, setVersionLoading] = useState(true);
  const [checkingVersion, setCheckingVersion] = useState(false);
  const [versionRequestError, setVersionRequestError] = useState('');
  const [saved, setSaved] = useState(false);
  const [error, setError] = useState('');
  const [cleanupTarget, setCleanupTarget] = useState<AuditCleanupTarget | null>(null);
  const [cleaningAudit, setCleaningAudit] = useState(false);
  const cleanupConfirmation = useDisclosure();
  const { showToast } = useToast();

  const load = useCallback(async () => {
    try {
      const response = await apiFetch<SettingsResponse>('/api/settings');
      setSettings(response);
      setForm(settingsForm(response));
      setError('');
    } catch (requestError) {
      setError(requestError instanceof Error ? requestError.message : '无法加载设置');
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => { void load(); }, [load]);

  useEffect(() => {
    let active = true;
    void apiFetch<VersionInfo>('/api/version')
      .then((response) => {
        if (!active) return;
        setVersionInfo(response);
        setVersionRequestError('');
      })
      .catch((requestError) => {
        if (active) setVersionRequestError(errorMessage(requestError, '无法读取版本信息'));
      })
      .finally(() => {
        if (active) setVersionLoading(false);
      });
    return () => { active = false; };
  }, []);

  const update = <K extends keyof SettingsForm>(key: K, value: SettingsForm[K]) => {
    setForm((current) => ({ ...current, [key]: value }));
    setSaved(false);
    setError('');
  };

  const save = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (!form.capy_api_base_url.trim() || !form.clerk_api_base_url.trim() || !form.capy_client_id.trim() || !form.capy_client_surface.trim() || !form.capy_timezone.trim() || !form.mail_api_base_url.trim()) {
      setError('必填设置不能为空');
      showToast('error', '保存设置失败', '必填设置不能为空');
      return;
    }
    if (!Number.isInteger(form.request_timeout_seconds) || form.request_timeout_seconds < 5 || form.request_timeout_seconds > 600) {
      setError('请求超时必须是 5-600 之间的整数');
      showToast('error', '保存设置失败', '请求超时必须是 5-600 之间的整数');
      return;
    }
    if (!validAuditRetentionDays(form.audit_retention_days) || !validAuditRetentionDays(form.audit_detail_retention_days)) {
      const message = `审计日志保留天数必须是 1-${maxAuditRetentionDays} 之间的整数`;
      setError(message);
      showToast('error', '保存设置失败', message);
      return;
    }
    if (!Number.isInteger(form.device_pool_size) || form.device_pool_size < 1 || form.device_pool_size > 20) {
      const message = '设备容器数量必须是 1-20 之间的整数';
      setError(message);
      showToast('error', '保存设置失败', message);
      return;
    }
    if (!form.device_image.trim()) {
      setError('设备镜像不能为空');
      showToast('error', '保存设置失败', '设备镜像不能为空');
      return;
    }
    setSaving(true);
    setSaved(false);
    try {
      const payload: Record<string, unknown> = { ...form };
      if (adminPassword) payload.admin_password = adminPassword;
      const response = await apiFetch<SettingsResponse>('/api/settings', jsonRequest('PUT', payload));
      setSettings(response);
      setForm(settingsForm(response));
      setAdminPassword('');
      setSaved(true);
      setError('');
      showToast('success', '设置保存成功', '新配置已立即生效');
    } catch (requestError) {
      showToast('error', '保存设置失败', errorMessage(requestError, '请检查配置后重试'));
    } finally {
      setSaving(false);
    }
  };

  const requestAuditCleanup = (target: AuditCleanupTarget) => {
    const days = target === 'records' ? form.audit_retention_days : form.audit_detail_retention_days;
    if (!validAuditRetentionDays(days)) {
      showToast('error', '无法清理日志', `保留天数必须是 1-${maxAuditRetentionDays} 之间的整数`);
      return;
    }
    setCleanupTarget(target);
    cleanupConfirmation.onOpen();
  };

  const cleanAuditLogs = async () => {
    if (!cleanupTarget) return;
    const days = cleanupTarget === 'records' ? form.audit_retention_days : form.audit_detail_retention_days;
    setCleaningAudit(true);
    try {
      const endpoint = cleanupTarget === 'records' ? '/api/audit/cleanup/records' : '/api/audit/cleanup/details';
      const result = await apiFetch<AuditCleanupResponse>(endpoint, jsonRequest('POST', { days }));
      cleanupConfirmation.onClose();
      showToast(
        'success',
        cleanupTarget === 'records' ? '审计记录清理完成' : '详细日志清理完成',
        cleanupTarget === 'records'
          ? `已删除 ${result.affected.toLocaleString()} 条 ${days} 天前的审计记录`
          : `已清除 ${result.affected.toLocaleString()} 条 ${days} 天前记录的详细内容`,
      );
      setCleanupTarget(null);
    } catch (requestError) {
      showToast('error', '日志清理失败', errorMessage(requestError, '请稍后重试'));
    } finally {
      setCleaningAudit(false);
    }
  };

  const checkApplicationVersion = async () => {
    setCheckingVersion(true);
    setVersionRequestError('');
    try {
      const response = await apiFetch<VersionInfo>('/api/version?refresh=1');
      setVersionInfo(response);
      if (response.check_error) {
        showToast('error', '检查更新失败', response.check_error);
      } else if (response.update_available) {
        showToast('success', '发现新版本', `最新稳定版本为 ${displayVersion(response.latest_version)}`);
      } else if (response.current_version === 'dev') {
        showToast('success', '检查完成', `当前为开发构建，最新稳定版本为 ${displayVersion(response.latest_version)}`);
      } else {
        showToast('success', '已是最新版本', displayVersion(response.current_version));
      }
    } catch (requestError) {
      const message = errorMessage(requestError, '无法读取版本信息');
      setVersionRequestError(message);
      showToast('error', '检查更新失败', message);
    } finally {
      setCheckingVersion(false);
    }
  };

  const isDirty = Boolean(settings) && (
    form.capy_api_base_url !== settings?.capy_api_base_url || form.clerk_api_base_url !== settings?.clerk_api_base_url ||
    form.capy_client_id !== settings?.capy_client_id || form.capy_client_surface !== settings?.capy_client_surface ||
    form.capy_client_features !== settings?.capy_client_features || form.capy_timezone !== settings?.capy_timezone ||
    form.proxy_url !== settings?.proxy_url || form.cloud_only !== settings?.cloud_only ||
    form.capy_device_id !== settings?.capy_device_id || form.mail_api_base_url !== settings?.mail_api_base_url ||
    form.browser_path !== settings?.browser_path || form.browser_remote_url !== settings?.browser_remote_url ||
    form.device_pool_enabled !== settings?.device_pool_enabled || form.device_pool_size !== settings?.device_pool_size ||
    form.device_image !== settings?.device_image ||
    Boolean(form.mail_api_key) || form.audit_debug_enabled !== settings?.audit_debug_enabled ||
    form.system_prompt_enabled !== settings?.system_prompt_enabled || form.system_prompt !== settings?.system_prompt ||
    form.request_timeout_seconds !== settings?.request_timeout_seconds || form.audit_retention_days !== settings?.audit_retention_days ||
    form.audit_detail_retention_days !== settings?.audit_detail_retention_days || Boolean(adminPassword)
  );
  const repositoryURL = versionInfo?.repository_url || '';
  const updateCheckEnabled = Boolean(repositoryURL);
  const developmentBuild = versionInfo?.current_version === 'dev';

  return (
    <PageShell title="系统设置" description="Capy 接入配置、项目信息与版本更新">
      {error ? <div className="flex items-start gap-2 rounded-md border border-red-200 bg-red-50 px-4 py-3 text-sm text-red-700" role="alert"><AlertCircle className="mt-0.5 shrink-0" size={16} />{error}</div> : null}

      <section className="overflow-hidden rounded-lg border border-zinc-200 bg-white">
        <div className="flex flex-col gap-3 border-b border-zinc-100 px-5 py-4 sm:flex-row sm:items-center sm:justify-between sm:px-6">
          <div className="flex items-center gap-3"><span className="flex h-9 w-9 shrink-0 items-center justify-center rounded-lg bg-zinc-900 text-white"><Github size={18} /></span><div><h2 className="text-sm font-semibold text-zinc-900">项目信息</h2><p className="mt-0.5 text-xs text-zinc-500">程序版本、源代码仓库与更新状态</p></div></div>
          <Button isDisabled={versionLoading || !updateCheckEnabled} isLoading={checkingVersion} radius="sm" size="sm" startContent={checkingVersion ? null : <RefreshCw size={15} />} type="button" variant="bordered" onPress={() => void checkApplicationVersion()}>检查更新</Button>
        </div>
        {versionLoading ? (
          <div className="grid gap-4 px-5 py-6 sm:grid-cols-3 sm:px-6">{Array.from({ length: 3 }).map((_, index) => <Skeleton key={index} className="h-12 w-full rounded-md" />)}</div>
        ) : (
          <div>
            <dl className="grid gap-5 px-5 py-5 sm:grid-cols-3 sm:px-6">
              <div><dt className="text-xs text-zinc-500">当前版本</dt><dd className="mt-1 font-mono text-sm font-semibold text-zinc-900">{displayVersion(versionInfo?.current_version)}</dd></div>
              <div><dt className="text-xs text-zinc-500">最新稳定版本</dt><dd className="mt-1 font-mono text-sm font-semibold text-zinc-900">{displayVersion(versionInfo?.latest_version)}</dd></div>
              <div><dt className="text-xs text-zinc-500">最近检查</dt><dd className="mt-1 text-sm font-medium text-zinc-800" title={versionInfo?.checked_at}>{versionInfo?.checked_at ? formatDateTime(versionInfo.checked_at) : '尚未检查'}</dd></div>
            </dl>
            {repositoryURL ? <dl className="border-t border-zinc-100 px-5 py-4 sm:px-6">
              <div className="grid gap-1 sm:grid-cols-[140px_minmax(0,1fr)] sm:items-center"><dt className="text-xs text-zinc-500">GitHub 仓库</dt><dd className="min-w-0"><a className="inline-flex max-w-full items-center gap-1.5 break-all font-mono text-xs font-medium text-blue-600 hover:text-blue-800" href={repositoryURL} rel="noreferrer" target="_blank"><span>{repositoryURL}</span><ExternalLink className="shrink-0" size={14} /></a></dd></div>
            </dl> : null}
            <div className="border-t border-zinc-100 px-5 py-4 sm:px-6">
              {!updateCheckEnabled ? <div className="flex items-center gap-2 rounded-md border border-zinc-200 bg-zinc-50 px-3 py-2.5 text-sm text-zinc-600"><AlertCircle className="shrink-0" size={16} />未配置更新仓库，无法检查更新</div>
                : versionRequestError || versionInfo?.check_error ? <div className="flex items-start gap-2 rounded-md border border-red-200 bg-red-50 px-3 py-2.5 text-sm text-red-700" role="alert"><AlertCircle className="mt-0.5 shrink-0" size={16} /><span>更新检查失败：{versionRequestError || versionInfo?.check_error}</span></div>
                  : versionInfo?.update_available ? <div className="flex flex-col gap-3 rounded-md border border-amber-200 bg-amber-50 px-3 py-2.5 text-sm text-amber-800 sm:flex-row sm:items-center sm:justify-between"><span className="flex items-center gap-2"><ArrowUpCircle className="shrink-0" size={16} />发现新版本 {displayVersion(versionInfo.latest_version)}</span>{versionInfo.release_url ? <Button as="a" className="text-amber-800" endContent={<ExternalLink size={14} />} href={versionInfo.release_url} radius="sm" rel="noreferrer" size="sm" target="_blank" variant="light">查看版本</Button> : null}</div>
                    : developmentBuild ? <div className="flex items-start gap-2 rounded-md border border-blue-200 bg-blue-50 px-3 py-2.5 text-sm text-blue-700"><AlertCircle className="mt-0.5 shrink-0" size={16} /><span>当前运行开发构建，无法与正式版本自动比较；GitHub 最新稳定版本为 {displayVersion(versionInfo?.latest_version)}。</span></div>
                      : versionInfo?.latest_version ? <div className="flex items-center gap-2 rounded-md border border-emerald-200 bg-emerald-50 px-3 py-2.5 text-sm text-emerald-700"><Check className="shrink-0" size={16} />当前已是最新稳定版本</div>
                        : <div className="flex items-center gap-2 rounded-md border border-zinc-200 bg-zinc-50 px-3 py-2.5 text-sm text-zinc-600"><AlertCircle className="shrink-0" size={16} />尚未获得最新版本信息</div>}
            </div>
            {versionInfo?.release_notes ? <div className="border-t border-zinc-100 px-5 py-5 sm:px-6"><div className="mb-2 flex items-center justify-between gap-3"><h3 className="text-sm font-semibold text-zinc-900">最新版本更新日志</h3>{versionInfo.published_at ? <span className="text-xs text-zinc-400">发布于 {formatDateTime(versionInfo.published_at)}</span> : null}</div><pre className="max-h-64 overflow-auto whitespace-pre-wrap break-words rounded-md bg-zinc-50 p-4 font-mono text-xs leading-5 text-zinc-600">{versionInfo.release_notes}</pre></div> : null}
          </div>
        )}
      </section>

      <form className="space-y-5" onSubmit={save}>
        <section className="overflow-hidden rounded-lg border border-zinc-200 bg-white">
          <div className="flex items-center justify-between border-b border-zinc-100 px-5 py-4 sm:px-6"><div className="flex items-center gap-3"><span className="flex h-9 w-9 items-center justify-center rounded-lg bg-blue-50 text-blue-600"><Network size={18} /></span><div><h2 className="text-sm font-semibold text-zinc-900">Capy 接入</h2><p className="mt-0.5 text-xs text-zinc-500">Capy 网页版 API、Clerk 登录服务与客户端标识</p></div></div><Chip className="border-zinc-200 bg-white text-zinc-600" radius="sm" size="sm" startContent={<StatusDot tone={error ? 'danger' : 'success'} />} variant="bordered">{error ? '配置异常' : '已加载'}</Chip></div>
          {loading ? <div className="grid gap-5 px-5 py-6 sm:grid-cols-2 sm:px-6">{Array.from({ length: 6 }).map((_, index) => <Skeleton key={index} className="h-14 w-full rounded-md" />)}</div> : (
            <div className="grid gap-5 px-5 py-6 sm:grid-cols-2 sm:px-6">
              <Input isRequired label="Capy API 地址" labelPlacement="outside" radius="sm" value={form.capy_api_base_url} onValueChange={(value) => update('capy_api_base_url', value)} />
              <Input isRequired label="Clerk API 地址" labelPlacement="outside" radius="sm" value={form.clerk_api_base_url} onValueChange={(value) => update('clerk_api_base_url', value)} />
              <Input isRequired description="16-64 位，用于 x-capy-client-id 请求头" label="Capy Client ID" labelPlacement="outside" radius="sm" value={form.capy_client_id} classNames={{ input: 'font-mono text-sm' }} onValueChange={(value) => update('capy_client_id', value)} />
              <Input isRequired description="用于 x-capy-client-surface 请求头" label="Client Surface" labelPlacement="outside" radius="sm" value={form.capy_client_surface} onValueChange={(value) => update('capy_client_surface', value)} />
              <Input description="逗号分隔，用于 x-capy-client-features 请求头" label="Client Features" labelPlacement="outside" radius="sm" value={form.capy_client_features} classNames={{ input: 'font-mono text-sm' }} onValueChange={(value) => update('capy_client_features', value)} />
              <Input isRequired description="用于 x-capy-timezone 请求头" label="时区" labelPlacement="outside" radius="sm" value={form.capy_timezone} onValueChange={(value) => update('capy_timezone', value)} />
              <Input description="可选，如 http://127.0.0.1:7897；留空则使用环境代理。Ads 模型在部分区域需要代理" label="出站代理 URL" labelPlacement="outside" placeholder="http://127.0.0.1:7897" radius="sm" value={form.proxy_url} classNames={{ input: 'font-mono text-sm' }} onValueChange={(value) => update('proxy_url', value)} />
              <Input description="可选，指定后优先使用该设备；留空则自动选择在线设备" label="设备 ID 覆盖" labelPlacement="outside" placeholder="device_..." radius="sm" value={form.capy_device_id} classNames={{ input: 'font-mono text-sm' }} onValueChange={(value) => update('capy_device_id', value)} />
              <div className="flex items-center justify-between gap-4 rounded-md border border-zinc-200 px-4 py-3 sm:col-span-2">
                <div><p className="text-sm font-medium text-zinc-800">仅使用云端 Machine</p><p className="mt-1 text-xs leading-5 text-zinc-500">关闭时优先使用已配对的本地设备（推荐，云端 Machine 需要 credits）；开启后不传 device，直接走云端。</p></div>
                <Switch aria-label="仅使用云端 Machine" color="primary" isSelected={form.cloud_only} onValueChange={(selected) => update('cloud_only', selected)}><span className="text-sm text-zinc-600">{form.cloud_only ? '已开启' : '已关闭'}</span></Switch>
              </div>
            </div>
          )}
        </section>

        <section className="overflow-hidden rounded-lg border border-zinc-200 bg-white">
          <div className="flex items-center gap-3 border-b border-zinc-100 px-5 py-4 sm:px-6"><span className="flex h-9 w-9 items-center justify-center rounded-lg bg-indigo-50 text-indigo-700"><Monitor size={18} /></span><div><h2 className="text-sm font-semibold text-zinc-900">自动设备池</h2><p className="mt-0.5 text-xs text-zinc-500">自动启动设备容器为账号上线设备；检测到账号被封禁时切换到下一个账号并重新注册设备</p></div></div>
          <div className="grid gap-5 px-5 py-6 sm:grid-cols-2 sm:px-6">
            <div className="flex items-center justify-between gap-4 rounded-md border border-zinc-200 px-4 py-3 sm:col-span-2">
              <div><p className="text-sm font-medium text-zinc-800">启用自动设备池</p><p className="mt-1 text-xs leading-5 text-zinc-500">默认启用并启动 3 个设备容器。需要为网关挂载 /var/run/docker.sock；未挂载时仅显示 Docker 不可用，不影响网关本身。</p></div>
              <Switch aria-label="启用自动设备池" color="primary" isSelected={form.device_pool_enabled} onValueChange={(selected) => update('device_pool_enabled', selected)}><span className="text-sm text-zinc-600">{form.device_pool_enabled ? '已开启' : '已关闭'}</span></Switch>
            </div>
            <Input description="默认 3，范围 1-20" isRequired label="设备容器数量" labelPlacement="outside" max={20} min={1} radius="sm" step={1} type="number" value={String(form.device_pool_size)} onValueChange={(value) => update('device_pool_size', Number(value) || 0)} />
            <Input description="设备服务镜像，例如 thanatosxingyu/capy2api-device:latest" isRequired label="设备容器镜像" labelPlacement="outside" radius="sm" value={form.device_image} classNames={{ input: 'font-mono text-sm' }} onValueChange={(value) => update('device_image', value)} />
            <div className="rounded-md border border-amber-200 bg-amber-50 px-4 py-3 text-xs leading-5 text-amber-800 sm:col-span-2">
              设备容器会使用账号邮箱和加密保存的登录密码自动登录 Capy 客户端。账号被封禁后会停止并删除对应设备容器，再选择下一个可用账号自动上线。
            </div>
          </div>
        </section>

        <section className="overflow-hidden rounded-lg border border-zinc-200 bg-white">
          <div className="flex items-center gap-3 border-b border-zinc-100 px-5 py-4 sm:px-6"><span className="flex h-9 w-9 items-center justify-center rounded-lg bg-sky-50 text-sky-700"><Mail size={18} /></span><div><h2 className="text-sm font-semibold text-zinc-900">账号注册与 JesusMail</h2><p className="mt-0.5 text-xs text-zinc-500">自动注册账号时读取邮箱验证码，并采集 Capy 登录态</p></div></div>
          <div className="grid gap-5 px-5 py-6 sm:grid-cols-2 sm:px-6">
            <Input isRequired description="JesusMail 公共 API 地址，默认 https://mail.qlu.edu.kg" label="邮箱 API 地址" labelPlacement="outside" radius="sm" value={form.mail_api_base_url} classNames={{ input: 'font-mono text-sm' }} onValueChange={(value) => update('mail_api_base_url', value)} />
            <Input description={settings?.mail_api_key_configured ? '已配置 JesusMail API Key；留空表示保持当前值' : '尚未配置 JesusMail API Key，自动注册前请先填写'} label="JesusMail API Key" labelPlacement="outside" placeholder={settings?.mail_api_key_configured ? '已配置，留空保持不变' : '输入 JesusMail API Key'} radius="sm" type="password" value={form.mail_api_key} classNames={{ input: 'font-mono text-sm' }} onValueChange={(value) => update('mail_api_key', value)} />
            <div className="sm:col-span-2">
              <div className="flex items-center gap-2 text-xs text-zinc-500"><Monitor size={14} /><span>自动注册依赖本机桌面 Chrome 通过 Cloudflare Turnstile。Docker 内的 Linux Chromium 通常会被 Turnstile 拦截；推荐配置宿主机 Chrome 路径，或连接已开启远程调试的桌面 Chrome。</span></div>
            </div>
            <Input description="可选，例如 C:/Program Files/Google/Chrome/Application/chrome.exe；留空自动查找 Chrome/Edge" label="浏览器路径" labelPlacement="outside" placeholder="C:/Program Files/Google/Chrome/Application/chrome.exe" radius="sm" value={form.browser_path} classNames={{ input: 'font-mono text-sm' }} onValueChange={(value) => update('browser_path', value)} />
            <Input description="可选，例如 http://127.0.0.1:9222；配置后优先连接该 Chrome 远程调试地址" label="浏览器远程调试地址" labelPlacement="outside" placeholder="http://127.0.0.1:9222" radius="sm" value={form.browser_remote_url} classNames={{ input: 'font-mono text-sm' }} onValueChange={(value) => update('browser_remote_url', value)} />
            <div className="rounded-md border border-amber-200 bg-amber-50 px-4 py-3 text-xs leading-5 text-amber-800 sm:col-span-2">
              自动注册会通过 JesusMail 读取 6 位邮箱验证码并完成 Capy 初始化流程。任务结果会包含明文邮箱与密码，请在“账号管理”下载后妥善保管。
            </div>
          </div>
        </section>

        <section className="overflow-hidden rounded-lg border border-zinc-200 bg-white">
          <div className="flex items-center justify-between gap-3 border-b border-zinc-100 px-5 py-4 sm:px-6"><div className="flex items-center gap-3"><span className="flex h-9 w-9 items-center justify-center rounded-lg bg-emerald-50 text-emerald-700"><Settings2 size={18} /></span><div><h2 className="text-sm font-semibold text-zinc-900">系统提示词</h2><p className="mt-0.5 text-xs text-zinc-500">向模型请求自动添加一段系统指令</p></div></div><Switch aria-label="切换系统提示词" color="primary" isSelected={form.system_prompt_enabled} onValueChange={(selected) => update('system_prompt_enabled', selected)}><span className="text-sm text-zinc-600">{form.system_prompt_enabled ? '已开启' : '已关闭'}</span></Switch></div>
          <div className="space-y-4 px-5 py-6 sm:px-6"><Textarea description="{model} 会替换为当前请求的模型名称" label="提示词模板" labelPlacement="outside" minRows={6} radius="sm" value={form.system_prompt} classNames={{ input: 'font-mono text-sm' }} onValueChange={(value) => update('system_prompt', value)} /><div className="flex justify-end"><Button radius="sm" startContent={<RotateCcw size={15} />} type="button" variant="flat" onPress={() => update('system_prompt', settings?.default_system_prompt || '')}>重置为默认</Button></div></div>
        </section>

        <section className="overflow-hidden rounded-lg border border-zinc-200 bg-white">
          <div className="flex items-center gap-3 border-b border-zinc-100 px-5 py-4 sm:px-6"><span className="flex h-9 w-9 items-center justify-center rounded-lg bg-zinc-100 text-zinc-600"><Settings2 size={18} /></span><div><h2 className="text-sm font-semibold text-zinc-900">请求参数</h2><p className="mt-0.5 text-xs text-zinc-500">Capy 任务等待超时</p></div></div>
          <div className="grid gap-5 px-5 py-6 sm:grid-cols-2 sm:px-6">
            <Input isRequired description="5-600 秒；超时后会尝试中断 Capy 任务" label="请求超时（秒）" labelPlacement="outside" max={600} min={5} radius="sm" type="number" value={String(form.request_timeout_seconds)} onValueChange={(value) => update('request_timeout_seconds', Number(value) || 0)} />
          </div>
        </section>

        <section className="overflow-hidden rounded-lg border border-zinc-200 bg-white">
          <div className="flex items-center gap-3 border-b border-zinc-100 px-5 py-4 sm:px-6"><span className="flex h-9 w-9 items-center justify-center rounded-lg bg-violet-50 text-violet-700"><Bug size={18} /></span><div><h2 className="text-sm font-semibold text-zinc-900">请求审计</h2><p className="mt-0.5 text-xs text-zinc-500">详细内容记录与日志清理策略</p></div></div>
          <div className="flex flex-col gap-4 px-5 py-5 sm:flex-row sm:items-center sm:justify-between sm:px-6">
            <div><p className="text-sm font-medium text-zinc-800">审计调试模式</p><p className="mt-1 text-xs leading-5 text-amber-700">完整内容可能包含提示词、代码和其他敏感数据</p></div>
            <Switch aria-label="切换审计调试模式" color="primary" isSelected={form.audit_debug_enabled} onValueChange={(selected) => update('audit_debug_enabled', selected)}><span className="text-sm text-zinc-600">{form.audit_debug_enabled ? '已开启' : '已关闭'}</span></Switch>
          </div>
          <div className="grid border-t border-zinc-100 md:grid-cols-2 md:divide-x md:divide-zinc-100">
            <div className="space-y-4 px-5 py-5 sm:px-6">
              <div><p className="text-sm font-medium text-zinc-800">清理请求审计记录</p><p className="mt-1 text-xs leading-5 text-zinc-500">永久删除超过保留天数的完整审计记录，不影响账号和密钥累计统计。</p></div>
              <Input isRequired description="默认 30 天；保存设置后作为下次默认值" label="审计记录保留天数" classNames={{ base: "!mt-8" }} labelPlacement="outside" max={maxAuditRetentionDays} min={1} radius="sm" step={1} type="number" value={String(form.audit_retention_days)} onValueChange={(value) => update('audit_retention_days', Number(value) || 0)} />
              <Button color="danger" isDisabled={loading} radius="sm" startContent={<Trash2 size={15} />} type="button" variant="flat" onPress={() => requestAuditCleanup('records')}>清理过期记录</Button>
            </div>
            <div className="space-y-4 border-t border-zinc-100 px-5 py-5 sm:px-6 md:border-t-0">
              <div><p className="text-sm font-medium text-zinc-800">清理记录的详细日志</p><p className="mt-1 text-xs leading-5 text-zinc-500">保留审计摘要，仅清除过期记录的正文、Header、错误及重试详情。</p></div>
              <Input isRequired description="默认 30 天；保存设置后作为下次默认值" label="详细日志保留天数" classNames={{ base: "!mt-8" }} labelPlacement="outside" max={maxAuditRetentionDays} min={1} radius="sm" step={1} type="number" value={String(form.audit_detail_retention_days)} onValueChange={(value) => update('audit_detail_retention_days', Number(value) || 0)} />
              <Button color="danger" isDisabled={loading} radius="sm" startContent={<Trash2 size={15} />} type="button" variant="flat" onPress={() => requestAuditCleanup('details')}>清理过期详情</Button>
            </div>
          </div>
        </section>

        <section className="overflow-hidden rounded-lg border border-zinc-200 bg-white">
          <div className="flex items-center gap-3 border-b border-zinc-100 px-5 py-4 sm:px-6"><span className="flex h-9 w-9 items-center justify-center rounded-lg bg-amber-50 text-amber-700"><KeyRound size={18} /></span><div><h2 className="text-sm font-semibold text-zinc-900">敏感凭据</h2><p className="mt-0.5 text-xs text-zinc-500">留空表示保持当前值</p></div></div>
          <div className="grid gap-5 px-5 py-6 sm:grid-cols-2 sm:px-6"><Input label="新管理密码" labelPlacement="outside" placeholder="至少 6 位，留空保持当前密码" radius="sm" type="password" value={adminPassword} onValueChange={(value) => { setAdminPassword(value); setSaved(false); }} /></div>
        </section>

        <div className="flex flex-col-reverse gap-3 sm:flex-row sm:items-center sm:justify-between"><span className="text-xs text-zinc-400">配置文件：{settings?.data_path ? 'config.json' : '—'}</span><div className="flex items-center justify-end gap-3">{saved ? <span className="flex items-center gap-1.5 text-sm text-emerald-700" role="status"><Check size={16} />已保存</span> : null}<Button color="primary" isDisabled={!isDirty} isLoading={saving} radius="sm" startContent={saving ? null : <Save size={16} />} type="submit">保存设置</Button></div></div>
      </form>

      <Modal isDismissable={!cleaningAudit} isKeyboardDismissDisabled={cleaningAudit} isOpen={cleanupConfirmation.isOpen} radius="sm" size="md" onOpenChange={cleanupConfirmation.onOpenChange}>
        <ModalContent>{(onClose) => <><ModalHeader>{cleanupTarget === 'records' ? '确认清理审计记录' : '确认清理详细日志'}</ModalHeader><ModalBody><div className="rounded-md border border-red-200 bg-red-50 px-4 py-3 text-sm leading-6 text-red-700">{cleanupTarget === 'records' ? <>将永久删除 <strong>{form.audit_retention_days} 天前</strong>的全部请求审计记录，此操作不可恢复。</> : <>将清除 <strong>{form.audit_detail_retention_days} 天前</strong>审计记录中的正文、Header、错误和重试详情，摘要记录仍会保留。此操作不可恢复。</>}</div><p className="text-xs leading-5 text-zinc-500">清理使用当前输入的天数；如需下次继续使用该值，请点击页面底部的“保存设置”。</p></ModalBody><ModalFooter><Button isDisabled={cleaningAudit} radius="sm" variant="light" onPress={onClose}>取消</Button><Button color="danger" isLoading={cleaningAudit} radius="sm" startContent={cleaningAudit ? null : <Trash2 size={15} />} onPress={() => void cleanAuditLogs()}>确认清理</Button></ModalFooter></>}</ModalContent>
      </Modal>
    </PageShell>
  );
}
