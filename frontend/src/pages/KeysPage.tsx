import { useCallback, useEffect, useMemo, useState, type FormEvent } from 'react';
import { AlertCircle, Check, Copy, KeyRound, Link2, Pencil, Plus, Search, ShieldOff, Trash2 } from 'lucide-react';
import { Button, Checkbox, Chip, Input, Modal, ModalBody, ModalContent, ModalFooter, ModalHeader, Skeleton, Table, TableBody, TableCell, TableColumn, TableHeader, TableRow, Tooltip, useDisclosure } from '@heroui/react';
import { copyText } from '../clipboard';
import { EmptyState, PageShell } from '../components/PageShell';
import { useToast } from '../components/Toast';
import { apiFetch, type APIKeyRecord, type ModelRecord, errorMessage, formatDateTime, formatTokens, jsonRequest } from '../api';

function parseLimit(value: string) {
  const normalized = value.trim();
  if (!/^\d+$/.test(normalized)) return null;
  const parsed = Number(normalized);
  return Number.isSafeInteger(parsed) ? parsed : null;
}

function modelIsFree(model: ModelRecord) {
  return Boolean(model.free) || Boolean(model.ads) || (model.pricing?.input === 0 && model.pricing?.output === 0);
}

export default function KeysPage() {
  const [keys, setKeys] = useState<APIKeyRecord[]>([]);
  const [models, setModels] = useState<ModelRecord[]>([]);
  const [query, setQuery] = useState('');
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState('');
  const [error, setError] = useState('');
  const [name, setName] = useState('');
  const [allowedModels, setAllowedModels] = useState<string[]>([]);
  const [rpmLimit, setRPMLimit] = useState('0');
  const [concurrencyLimit, setConcurrencyLimit] = useState('0');
  const [routeStrategy, setRouteStrategy] = useState<'fill' | 'round_robin'>('fill');
  const [editing, setEditing] = useState<APIKeyRecord | null>(null);
  const [secret, setSecret] = useState('');
  const [copied, setCopied] = useState(false);
  const [copiedEndpoint, setCopiedEndpoint] = useState('');
  const [deleting, setDeleting] = useState<APIKeyRecord | null>(null);
  const creator = useDisclosure();
  const editor = useDisclosure();
  const confirmation = useDisclosure();
  const { showToast } = useToast();

  const load = useCallback(async () => {
    try {
      const [keyResponse, modelResponse] = await Promise.all([
        apiFetch<{ data: APIKeyRecord[] }>('/api/keys'),
        apiFetch<{ data: ModelRecord[] }>('/api/models'),
      ]);
      setKeys(keyResponse.data || []);
      setModels((modelResponse.data || [])
        .sort((left, right) => Number(modelIsFree(right)) - Number(modelIsFree(left)) || Number(right.enabled) - Number(left.enabled) || left.alias.localeCompare(right.alias)));
      setError('');
    } catch (requestError) {
      setError(requestError instanceof Error ? requestError.message : '无法加载密钥');
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => { void load(); }, [load]);

  const freeAliases = useMemo(() => models.filter(modelIsFree).map((model) => model.alias), [models]);

  const endpoints = useMemo(() => {
    const origin = typeof window !== 'undefined' ? window.location.origin : 'http://localhost:9487';
    return [
      { label: 'OpenAI 兼容 Base URL', hint: 'OpenAI SDK 通用地址', value: `${origin}/v1` },
      { label: 'Chat Completions 协议', hint: 'POST /v1/chat/completions', value: `${origin}/v1/chat/completions` },
      { label: 'Responses 协议', hint: 'POST /v1/responses', value: `${origin}/v1/responses` },
      { label: '模型列表', hint: 'GET /v1/models', value: `${origin}/v1/models` },
    ];
  }, []);

  const filtered = useMemo(() => {
    const normalized = query.trim().toLowerCase();
    return keys.filter((key) => !normalized || key.name.toLowerCase().includes(normalized) || key.prefix.toLowerCase().includes(normalized));
  }, [keys, query]);

  const resetForm = (key?: APIKeyRecord) => {
    setName(key?.name || '');
    setAllowedModels(key ? (key.allowed_models || []) : freeAliases);
    setRPMLimit(String(key?.rpm_limit || 0));
    setConcurrencyLimit(String(key?.concurrency_limit || 0));
    setRouteStrategy(key?.route_strategy || 'fill');
  };

  const readForm = (action: string) => {
    const rpm = parseLimit(rpmLimit);
    const concurrency = parseLimit(concurrencyLimit);
    if (!name.trim()) {
      showToast('error', `${action}密钥失败`, '请输入密钥名称');
      return null;
    }
    if (rpm === null || concurrency === null) {
      showToast('error', `${action}密钥失败`, 'RPM 与并发上限必须是大于或等于 0 的整数');
      return null;
    }
    return { name: name.trim(), allowed_models: allowedModels, rpm_limit: rpm, concurrency_limit: concurrency, route_strategy: routeStrategy };
  };

  const openCreate = () => {
    resetForm();
    setSecret('');
    setCopied(false);
    creator.onOpen();
  };

  const createKey = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    const values = readForm('创建');
    if (!values) return;
    setBusy('create');
    try {
      const response = await apiFetch<{ key: APIKeyRecord; secret: string }>('/api/keys', jsonRequest('POST', values));
      setSecret(response.secret);
      await load();
      showToast('success', '密钥创建成功', `“${response.key.name}”已创建，可随时在列表中再次复制`);
    } catch (requestError) {
      showToast('error', '创建密钥失败', errorMessage(requestError, '请稍后重试'));
    } finally {
      setBusy('');
    }
  };

  const openEdit = (key: APIKeyRecord) => {
    setEditing(key);
    resetForm(key);
    editor.onOpen();
  };

  const updateKey = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (!editing) return;
    const values = readForm('保存');
    if (!values) return;
    setBusy(`edit:${editing.id}`);
    try {
      const updated = await apiFetch<APIKeyRecord>(`/api/keys/${editing.id}`, jsonRequest('PATCH', values));
      await load();
      editor.onClose();
      setEditing(null);
      showToast('success', '密钥已更新', `“${updated.name}”的配置已生效`);
    } catch (requestError) {
      showToast('error', '保存密钥失败', errorMessage(requestError, '请稍后重试'));
    } finally {
      setBusy('');
    }
  };

  const toggleKey = async (key: APIKeyRecord) => {
    setBusy(`toggle:${key.id}`);
    try {
      await apiFetch(`/api/keys/${key.id}`, jsonRequest('PATCH', { enabled: !key.enabled }));
      await load();
      showToast('success', key.enabled ? '密钥已撤销' : '密钥已恢复', `“${key.name}”状态已更新`);
    } catch (requestError) {
      showToast('error', key.enabled ? '撤销密钥失败' : '恢复密钥失败', errorMessage(requestError, '请稍后重试'));
    } finally {
      setBusy('');
    }
  };

  const deleteKey = async () => {
    if (!deleting) return;
    const keyName = deleting.name;
    setBusy(`delete:${deleting.id}`);
    try {
      await apiFetch(`/api/keys/${deleting.id}`, { method: 'DELETE' });
      confirmation.onClose();
      setDeleting(null);
      await load();
      showToast('success', '密钥已删除', `“${keyName}”已永久删除`);
    } catch (requestError) {
      showToast('error', '删除密钥失败', errorMessage(requestError, '请稍后重试'));
    } finally {
      setBusy('');
    }
  };

  const copySecret = async () => {
    try {
      await copyText(secret);
      setCopied(true);
      showToast('success', '复制成功', 'API 密钥已复制到剪贴板');
    } catch (copyError) {
      showToast('error', '复制失败', errorMessage(copyError, '请手动选择并复制密钥'));
    }
  };

  const copyKeySecret = async (key: APIKeyRecord) => {
    if (!key.secret) {
      showToast('error', '无法复制密钥', '该密钥创建于旧版本，无法再次查看；请重新创建密钥');
      return;
    }
    try {
      await copyText(key.secret);
      showToast('success', '复制成功', `“${key.name}”的完整密钥已复制到剪贴板`);
    } catch (copyError) {
      showToast('error', '复制失败', errorMessage(copyError, '请稍后重试'));
    }
  };

  const copyEndpoint = async (value: string, label: string) => {
    try {
      await copyText(value);
      setCopiedEndpoint(value);
      showToast('success', '复制成功', `${label} 已复制到剪贴板`);
    } catch (copyError) {
      showToast('error', '复制失败', errorMessage(copyError, '请手动复制地址'));
    }
  };

  const toggleModel = (alias: string, selected: boolean) => {
    setAllowedModels((current) => selected ? [...current.filter((item) => item !== alias), alias] : current.filter((item) => item !== alias));
  };

  const formFields = () => <>
    <Input autoFocus isRequired label="名称" labelPlacement="outside" placeholder="例如：生产服务" radius="sm" value={name} onValueChange={setName} />
    <div>
      <label className="mb-2 block text-sm font-medium text-zinc-700" htmlFor="route-strategy">路由策略</label>
      <select id="route-strategy" className="h-10 w-full rounded-md border border-zinc-200 bg-white px-3 text-sm text-zinc-800 outline-none focus:border-blue-500" value={routeStrategy} onChange={(event) => setRouteStrategy(event.target.value as 'fill' | 'round_robin')}>
        <option value="fill">填充：同一 Key + 模型固定账号</option>
        <option value="round_robin">轮询：每次请求随机账号</option>
      </select>
      <p className="mt-2 text-xs leading-5 text-zinc-400">填充模式会在账号失效或被封禁后自动切换，并优先按模型套餐分流。</p>
    </div>
    <div className="grid gap-4 sm:grid-cols-2">
      <Input description="0 表示不限" label="RPM 上限" labelPlacement="outside" min={0} radius="sm" step={1} type="number" value={rpmLimit} onValueChange={setRPMLimit} />
      <Input description="0 表示不限" label="并发上限" labelPlacement="outside" min={0} radius="sm" step={1} type="number" value={concurrencyLimit} onValueChange={setConcurrencyLimit} />
    </div>
    <div>
      <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
        <p className="text-sm font-medium text-zinc-700">可用模型（已选 {allowedModels.length}）</p>
        <div className="flex items-center gap-2 text-xs">
          <button className="text-blue-600 hover:underline" type="button" onClick={() => setAllowedModels(freeAliases)}>仅免费模型</button>
          <button className="text-zinc-500 hover:underline" type="button" onClick={() => setAllowedModels([])}>清空</button>
        </div>
      </div>
      <div className="max-h-52 space-y-2 overflow-y-auto rounded-md border border-zinc-200 p-3">
        {models.map((model) => <Checkbox key={model.upstream} isSelected={allowedModels.includes(model.alias)} size="sm" onValueChange={(selected) => toggleModel(model.alias, selected)}><span className="flex items-center gap-2 font-mono text-xs">{model.alias}{modelIsFree(model) ? <Chip color="success" radius="sm" size="sm" variant="flat">免费</Chip> : null}{!model.enabled ? <Chip color="default" radius="sm" size="sm" variant="flat">未启用</Chip> : null}</span></Checkbox>)}
        {!models.length ? <p className="py-3 text-center text-sm text-zinc-400">暂无模型；留空代表允许全部未来模型</p> : null}
      </div>
      <p className="mt-2 text-xs text-zinc-400">新建密钥默认选中免费模型；其他模型也会全部列出，未启用模型需先在模型管理启用。</p>
    </div>
  </>;

  const activeCount = keys.filter((key) => key.enabled && (!key.expires_at || new Date(key.expires_at) > new Date())).length;

  return (
    <PageShell title="密钥管理" description="签发、限制和撤销外部 OpenAI 兼容访问凭据" action={{ label: '创建密钥', icon: Plus, onPress: openCreate }}>
      {error ? <div className="flex items-start gap-2 rounded-md border border-red-200 bg-red-50 px-4 py-3 text-sm text-red-700" role="alert"><AlertCircle className="mt-0.5 shrink-0" size={16} />{error}</div> : null}

      <section className="overflow-hidden rounded-lg border border-zinc-200 bg-white">
        <div className="flex items-center gap-3 border-b border-zinc-100 px-5 py-4">
          <span className="flex h-9 w-9 items-center justify-center rounded-lg bg-blue-50 text-blue-700"><Link2 size={18} /></span>
          <div>
            <h2 className="text-sm font-semibold text-zinc-900">接口地址</h2>
            <p className="mt-0.5 text-xs text-zinc-500">将 API Key 放入 Authorization: Bearer 请求头</p>
          </div>
        </div>
        <div className="grid divide-y divide-zinc-100 md:grid-cols-2 md:divide-x md:divide-y-0">
          {endpoints.map((endpoint) => (
            <div key={endpoint.value} className="flex items-center justify-between gap-3 px-5 py-3.5">
              <div className="min-w-0">
                <p className="text-xs font-medium text-zinc-700">{endpoint.label}</p>
                <p className="mt-0.5 text-[11px] text-zinc-400">{endpoint.hint}</p>
                <code className="mt-1 block truncate font-mono text-xs text-zinc-800" title={endpoint.value}>{endpoint.value}</code>
              </div>
              <Tooltip content="复制地址">
                <Button isIconOnly aria-label={`复制 ${endpoint.label}`} color={copiedEndpoint === endpoint.value ? 'success' : 'default'} radius="sm" size="sm" variant="flat" onPress={() => void copyEndpoint(endpoint.value, endpoint.label)}>
                  {copiedEndpoint === endpoint.value ? <Check size={15} /> : <Copy size={15} />}
                </Button>
              </Tooltip>
            </div>
          ))}
        </div>
      </section>

      <section className="grid gap-4 sm:grid-cols-3">
        <div className="rounded-lg border border-zinc-200 bg-white px-5 py-4"><p className="text-xs text-zinc-500">密钥总数</p><p className="mt-1 text-xl font-semibold text-zinc-900">{keys.length}</p></div>
        <div className="rounded-lg border border-zinc-200 bg-white px-5 py-4"><p className="text-xs text-zinc-500">当前有效</p><p className="mt-1 text-xl font-semibold text-emerald-600">{activeCount}</p></div>
        <div className="rounded-lg border border-zinc-200 bg-white px-5 py-4"><p className="text-xs text-zinc-500">累计请求</p><p className="mt-1 text-xl font-semibold text-zinc-900">{formatTokens(keys.reduce((sum, key) => sum + key.request_count, 0))}</p></div>
      </section>

      <section className="overflow-hidden rounded-lg border border-zinc-200 bg-white">
        <div className="border-b border-zinc-100 p-4"><Input aria-label="搜索密钥" className="w-full sm:max-w-xs" classNames={{ inputWrapper: 'h-10 rounded-md border border-zinc-200 bg-white shadow-none' }} placeholder="搜索名称或前缀" radius="sm" startContent={<Search size={16} className="text-zinc-400" />} value={query} variant="bordered" onValueChange={setQuery} /></div>
        {loading ? <div className="space-y-3 p-5">{Array.from({ length: 4 }).map((_, index) => <Skeleton key={index} className="h-14 w-full rounded-md" />)}</div> : (
          <div className="overflow-x-auto"><Table aria-label="API 密钥列表" removeWrapper classNames={{ th: 'bg-zinc-50 text-xs text-zinc-500', td: 'py-4 text-sm' }}>
            <TableHeader><TableColumn>名称</TableColumn><TableColumn>密钥</TableColumn><TableColumn>模型权限</TableColumn><TableColumn>路由 / 绑定账号</TableColumn><TableColumn>请求限制</TableColumn><TableColumn>请求 / Tokens</TableColumn><TableColumn>创建时间</TableColumn><TableColumn>最近使用</TableColumn><TableColumn>状态</TableColumn><TableColumn align="end">操作</TableColumn></TableHeader>
            <TableBody items={filtered} emptyContent={<EmptyState icon={KeyRound} title="尚未创建密钥" description="创建后可用于 OpenAI SDK 的 Bearer 认证" />}>
              {(key) => {
                const expired = Boolean(key.expires_at && new Date(key.expires_at) < new Date());
                return <TableRow key={key.id}>
                  <TableCell><p className="font-medium text-zinc-900">{key.name}</p><p className="mt-0.5 text-xs text-zinc-400">{key.id}</p></TableCell>
                  <TableCell><div className="flex items-center gap-2"><code className="font-mono text-xs text-zinc-600">{key.prefix}</code><Tooltip content={key.secret ? '复制完整密钥' : '旧密钥无法再次查看'}><Button isIconOnly aria-label="复制密钥" isDisabled={!key.secret} radius="sm" size="sm" variant="light" onPress={() => void copyKeySecret(key)}><Copy size={15} /></Button></Tooltip></div></TableCell>
                  <TableCell><span className="text-zinc-600">{key.allowed_models?.length ? `${key.allowed_models.length} 个模型` : '全部模型'}</span></TableCell>
                  <TableCell><div className="min-w-64 space-y-2"><Chip color={key.route_strategy === 'round_robin' ? 'default' : 'primary'} radius="sm" size="sm" variant="flat">{key.route_strategy === 'round_robin' ? '随机轮询' : '填充固定'}</Chip>{key.route_strategy === 'round_robin' ? <p className="text-xs text-zinc-400">每次请求随机选择账号</p> : key.route_bindings?.length ? key.route_bindings.map((binding) => <div key={binding.model} className="rounded-md border border-zinc-100 bg-zinc-50 px-2.5 py-2"><div className="flex items-center justify-between gap-2"><code className="truncate font-mono text-[11px] text-zinc-700" title={binding.model}>{binding.model}</code><span className="shrink-0 text-[11px] text-zinc-500">{binding.account_name || binding.account_id || '待分配'}</span></div><div className="mt-1 flex justify-between gap-2 text-[10px] text-zinc-400"><span>{binding.account_enabled ? '已启用' : '已暂停'}</span><span>{binding.account_status || '未知'}</span></div></div>) : <p className="text-xs text-zinc-400">请求后自动分配账号</p>}</div></TableCell>
                  <TableCell>{key.rpm_limit || key.concurrency_limit ? <div className="space-y-0.5 whitespace-nowrap text-xs text-zinc-600"><p>RPM {key.rpm_limit || '不限'}</p><p>并发 {key.concurrency_limit || '不限'}</p></div> : <span className="text-zinc-400">不限</span>}</TableCell>
                  <TableCell><p className="font-medium text-zinc-800">{formatTokens(key.request_count)} 次</p><p className="mt-0.5 text-xs text-zinc-400">{formatTokens(key.input_tokens + key.output_tokens)} tokens</p></TableCell>
                  <TableCell><span className="whitespace-nowrap text-zinc-500">{formatDateTime(key.created_at)}</span></TableCell>
                  <TableCell><span className="whitespace-nowrap text-zinc-500">{formatDateTime(key.last_used_at)}</span></TableCell>
                  <TableCell><Chip color={expired ? 'danger' : key.enabled ? 'success' : 'default'} radius="sm" size="sm" variant="flat">{expired ? '已过期' : key.enabled ? '有效' : '已撤销'}</Chip></TableCell>
                  <TableCell><div className="flex justify-end gap-1">
                    <Tooltip content="编辑密钥"><Button isIconOnly aria-label="编辑密钥" radius="sm" size="sm" variant="light" onPress={() => openEdit(key)}><Pencil size={16} /></Button></Tooltip>
                    <Tooltip content={key.enabled ? '撤销密钥' : '恢复密钥'}><Button isIconOnly aria-label={key.enabled ? '撤销密钥' : '恢复密钥'} color={key.enabled ? 'warning' : 'success'} isLoading={busy === `toggle:${key.id}`} radius="sm" size="sm" variant="light" onPress={() => void toggleKey(key)}>{key.enabled ? <ShieldOff size={16} /> : <Check size={16} />}</Button></Tooltip>
                    <Tooltip color="danger" content="删除密钥"><Button isIconOnly aria-label="删除密钥" color="danger" radius="sm" size="sm" variant="light" onPress={() => { setDeleting(key); confirmation.onOpen(); }}><Trash2 size={16} /></Button></Tooltip>
                  </div></TableCell>
                </TableRow>;
              }}
            </TableBody>
          </Table></div>
        )}
        <div className="border-t border-zinc-100 px-5 py-3 text-xs text-zinc-400">共 {filtered.length} 个密钥</div>
      </section>

      <Modal isOpen={creator.isOpen} radius="sm" scrollBehavior="inside" size="lg" onOpenChange={creator.onOpenChange}>
        <ModalContent>{(onClose) => secret ? <><ModalHeader>密钥已创建</ModalHeader><ModalBody><div className="rounded-md border border-emerald-200 bg-emerald-50 px-4 py-3 text-sm text-emerald-800">密钥已保存，可随时在密钥列表中再次复制。</div><div className="flex items-center gap-2"><Input isReadOnly aria-label="新 API 密钥" classNames={{ input: 'font-mono text-xs' }} radius="sm" value={secret} /><Button isIconOnly aria-label="复制密钥" color={copied ? 'success' : 'primary'} radius="sm" variant="flat" onPress={() => void copySecret()}>{copied ? <Check size={17} /> : <Copy size={17} />}</Button></div></ModalBody><ModalFooter><Button color="primary" radius="sm" onPress={onClose}>完成</Button></ModalFooter></> : <form onSubmit={createKey}><ModalHeader>创建 API 密钥</ModalHeader><ModalBody className="gap-5">{formFields()}</ModalBody><ModalFooter><Button radius="sm" variant="light" onPress={onClose}>取消</Button><Button color="primary" isLoading={busy === 'create'} radius="sm" type="submit">创建</Button></ModalFooter></form>}</ModalContent>
      </Modal>

      <Modal isOpen={editor.isOpen} radius="sm" scrollBehavior="inside" size="lg" onOpenChange={editor.onOpenChange}>
        <ModalContent>{(onClose) => <form onSubmit={updateKey}><ModalHeader>编辑 API 密钥</ModalHeader><ModalBody className="gap-5">{formFields()}</ModalBody><ModalFooter><Button radius="sm" variant="light" onPress={onClose}>取消</Button><Button color="primary" isLoading={busy === `edit:${editing?.id}`} radius="sm" type="submit">保存</Button></ModalFooter></form>}</ModalContent>
      </Modal>

      <Modal isOpen={confirmation.isOpen} radius="sm" size="sm" onOpenChange={confirmation.onOpenChange}>
        <ModalContent>{(onClose) => <><ModalHeader>删除密钥</ModalHeader><ModalBody><p className="text-sm leading-6 text-zinc-600">确认永久删除“{deleting?.name}”？使用该密钥的客户端将立即失去访问权限。</p></ModalBody><ModalFooter><Button radius="sm" variant="light" onPress={onClose}>取消</Button><Button color="danger" isLoading={busy === `delete:${deleting?.id}`} radius="sm" onPress={() => void deleteKey()}>确认删除</Button></ModalFooter></>}</ModalContent>
      </Modal>
    </PageShell>
  );
}
