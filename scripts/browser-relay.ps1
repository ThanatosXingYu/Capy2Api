param(
    [int]$ListenPort = 9338,
    [int]$TargetPort = 9340
)

Add-Type -TypeDefinition @"
using System;
using System.Net;
using System.Net.Sockets;
using System.Threading.Tasks;

public static class CapyBrowserRelay
{
    public static void Run(int listenPort, int targetPort)
    {
        var listener = new TcpListener(IPAddress.Any, listenPort);
        listener.Start();
        while (true)
        {
            var client = listener.AcceptTcpClient();
            Task.Run(async () =>
            {
                try
                {
                    using (client)
                    using (var target = new TcpClient())
                    {
                        await target.ConnectAsync("127.0.0.1", targetPort);
                        using (var clientStream = client.GetStream())
                        using (var targetStream = target.GetStream())
                        {
                            var upstream = clientStream.CopyToAsync(targetStream);
                            var downstream = targetStream.CopyToAsync(clientStream);
                            await Task.WhenAny(upstream, downstream);
                        }
                    }
                }
                catch
                {
                }
            });
        }
    }
}
"@

[CapyBrowserRelay]::Run($ListenPort, $TargetPort)
