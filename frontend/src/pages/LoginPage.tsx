import { useEffect, useState, type FormEvent } from 'react';
import { useLocation, useNavigate } from 'react-router-dom';
import { Check, Eye, EyeOff, LockKeyhole, ShieldCheck, Sparkles } from 'lucide-react';
import { Button, Input } from '@heroui/react';
import { useToast } from '../components/Toast';
import { apiFetch, errorMessage, jsonRequest } from '../api';

export default function LoginPage() {
  const navigate = useNavigate();
  const location = useLocation();
  const [mode, setMode] = useState<'checking' | 'login' | 'setup'>('checking');
  const [password, setPassword] = useState('');
  const [confirmPassword, setConfirmPassword] = useState('');
  const [showPassword, setShowPassword] = useState(false);
  const [error, setError] = useState('');
  const [isLoading, setIsLoading] = useState(false);
  const { showToast } = useToast();

  useEffect(() => {
    let active = true;
    void apiFetch<{ authenticated: boolean; setup_required: boolean }>('/api/auth/status').then((status) => {
      if (!active) return;
      if (status.authenticated) {
        navigate('/', { replace: true });
        return;
      }
      setMode(status.setup_required ? 'setup' : 'login');
    }).catch(() => {
      if (active) setMode('login');
    });
    return () => { active = false; };
  }, [navigate]);

  const handleSubmit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (!password.trim()) {
      const message = mode === 'setup' ? '请设置管理密码' : '请输入管理密码';
      setError(message);
      showToast('error', mode === 'setup' ? '设置密码失败' : '登录失败', message);
      return;
    }
    if (mode === 'setup') {
      if (password.length < 6) {
        setError('管理密码至少需要 6 位');
        showToast('error', '设置密码失败', '管理密码至少需要 6 位');
        return;
      }
      if (password !== confirmPassword) {
        setError('两次输入的密码不一致');
        showToast('error', '设置密码失败', '两次输入的密码不一致');
        return;
      }
    }
    setError('');
    setIsLoading(true);
    try {
      await apiFetch(mode === 'setup' ? '/api/auth/setup' : '/api/auth/login', jsonRequest('POST', { password }));
      showToast('success', mode === 'setup' ? '管理密码已设置' : '登录成功', mode === 'setup' ? '首次设置完成，已自动登录控制台' : '欢迎进入 Capy2Api 管理后台');
      const from = (location.state as { from?: string } | null)?.from;
      navigate(from && from !== '/login' ? from : '/', { replace: true });
    } catch (requestError) {
      const message = errorMessage(requestError, mode === 'setup' ? '请检查密码设置' : '请检查管理密码');
      setError(message);
      showToast('error', mode === 'setup' ? '设置密码失败' : '登录失败', message);
    } finally {
      setIsLoading(false);
    }
  };

  if (mode === 'checking') {
    return (
      <div className="flex min-h-screen items-center justify-center bg-zinc-50" role="status">
        <span className="h-7 w-7 animate-spin rounded-full border-2 border-zinc-200 border-t-blue-600" />
        <span className="sr-only">正在检查登录状态</span>
      </div>
    );
  }

  const isSetup = mode === 'setup';

  return (
    <div className="min-h-screen bg-white lg:grid lg:grid-cols-[minmax(380px,0.9fr)_minmax(520px,1.1fr)]">
      <section className="relative hidden min-h-screen overflow-hidden bg-zinc-950 px-10 py-9 lg:flex lg:flex-col lg:justify-between xl:px-16 xl:py-12">
        <div className="login-grid absolute inset-0 opacity-30" />
        <div className="relative flex items-center gap-3">
          <div className="flex h-10 w-10 items-center justify-center rounded-lg bg-blue-500 text-white"><Sparkles size={23} /></div>
          <div><p className="font-semibold text-white">Capy2Api</p><p className="text-xs text-zinc-500">OpenAI Compatible Gateway</p></div>
        </div>
        <div className="relative max-w-lg">
          <div className="mb-8 flex items-center gap-3"><span className="h-px w-10 bg-blue-500" /><span className="text-xs font-semibold uppercase text-blue-400">Gateway Console</span></div>
          <h1 className="text-4xl font-semibold leading-tight text-white xl:text-5xl">Capy 网页版<br />统一访问入口</h1>
          <p className="mt-5 max-w-md text-base leading-7 text-zinc-400">管理 Capy 登录态、设备配对、模型路由和 OpenAI 兼容密钥。</p>
          <div className="mt-10 grid max-w-md grid-cols-2 gap-px overflow-hidden rounded-lg border border-white/10 bg-white/10">
            {['登录态导入', '设备配对', '流式代理', 'Token 统计'].map((label) => (
              <div key={label} className="bg-zinc-950/90 px-5 py-4"><Check size={17} className="text-emerald-400" /><p className="mt-2 text-sm font-medium text-zinc-200">{label}</p></div>
            ))}
          </div>
        </div>
        <div className="relative flex items-center gap-2 text-xs text-zinc-500"><ShieldCheck size={15} className="text-emerald-500" />HttpOnly 管理会话</div>
      </section>

      <section className="flex min-h-screen items-center justify-center px-5 py-10 sm:px-8">
        <div className="w-full max-w-sm">
          <div className="mb-10 flex items-center gap-3 lg:hidden"><div className="flex h-10 w-10 items-center justify-center rounded-lg bg-zinc-950 text-white"><Sparkles size={23} /></div><div><p className="font-semibold text-zinc-950">Capy2Api</p><p className="text-xs text-zinc-500">OpenAI Gateway</p></div></div>
          <div className="mb-8"><div className="mb-5 flex h-11 w-11 items-center justify-center rounded-lg bg-blue-50 text-blue-600"><LockKeyhole size={21} /></div><h2 className="text-2xl font-semibold text-zinc-950">{isSetup ? '首次设置管理密码' : '登录管理控制台'}</h2><p className="mt-2 text-sm text-zinc-500">{isSetup ? '系统默认没有管理密码，请先设置密码后再进入控制台' : '请输入管理密码进入控制台'}</p></div>
          <form className="flex flex-col gap-5" onSubmit={handleSubmit}>
            <Input
              autoFocus isRequired errorMessage={isSetup ? undefined : error} isInvalid={!isSetup && Boolean(error)} label="管理密码" labelPlacement="outside"
              placeholder={isSetup ? '至少 6 位' : '输入密码'} radius="sm" type={showPassword ? 'text' : 'password'} value={password}
              classNames={{ label: 'text-sm font-medium text-zinc-700', inputWrapper: 'h-11 rounded-md border border-zinc-200 bg-white shadow-none data-[hover=true]:border-zinc-300 group-data-[focus=true]:border-blue-500' }}
              endContent={<button aria-label={showPassword ? '隐藏密码' : '显示密码'} className="text-zinc-400 hover:text-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-blue-500" type="button" onClick={() => setShowPassword((value) => !value)}>{showPassword ? <EyeOff size={18} /> : <Eye size={18} />}</button>}
              onValueChange={(value) => { setPassword(value); setError(''); }}
            />
            {isSetup ? (
              <Input
                isRequired errorMessage={error} isInvalid={Boolean(error)} label="确认密码" labelPlacement="outside"
                placeholder="再次输入管理密码" radius="sm" type={showPassword ? 'text' : 'password'} value={confirmPassword}
                classNames={{ label: 'text-sm font-medium text-zinc-700', inputWrapper: 'h-11 rounded-md border border-zinc-200 bg-white shadow-none data-[hover=true]:border-zinc-300 group-data-[focus=true]:border-blue-500' }}
                onValueChange={(value) => { setConfirmPassword(value); setError(''); }}
              />
            ) : null}
            <Button fullWidth color="primary" isLoading={isLoading} radius="sm" size="lg" type="submit">{isLoading ? (isSetup ? '正在设置' : '正在验证') : (isSetup ? '设置密码并进入' : '登录')}</Button>
          </form>
          <div className="mt-8 flex items-center gap-2 border-t border-zinc-100 pt-6 text-xs text-zinc-400"><Check size={14} className="text-emerald-500" />{isSetup ? '设置后立即进入控制台' : '会话有效期 12 小时'}</div>
        </div>
      </section>
    </div>
  );
}
