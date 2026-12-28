using System.Net;
using System.Net.Sockets;
using System.Text;
using System.Text.Json;
using System.Text.Json.Nodes;
using FluentAssertions;
using Google.Protobuf;
using Moq;
using ObjStore.SDK.Clients;
using ObjStore.SDK.Exceptions;
using ObjStore.SDK.Models;
using Objstore.V1;
using Xunit;
using ProtoLifecyclePolicy = Objstore.V1.LifecyclePolicy;

namespace ObjStore.SDK.Tests.Unit;

/// <summary>
/// A listed policy that only the storage provider can apply keeps its mark, and no client sends it
/// under another ID. A plain policy can be added again.
/// </summary>
public class ProviderOnlyPolicyTests
{
    private const string Listing =
        """
        [{"id":"tagged","prefix":"logs/","retention_seconds":3600,"action":"delete","provider_only":true},
         {"id":"plain","prefix":"tmp/","retention_seconds":3600,"action":"delete"}]
        """;

    [Fact]
    public async Task Rest_ProviderOnlyPolicy_RoundTrip()
    {
        var added = new List<string>();
        using var http = PolicyServer("http://localhost:8080", added);
        await RoundTrip(new RestClient(http), added);
    }

    [Fact]
    public async Task Quic_ProviderOnlyPolicy_RoundTrip()
    {
        var added = new List<string>();
        using var http = PolicyServer("https://localhost:4433", added);
        await RoundTrip(new QuicClient(http), added);
    }

    [Fact]
    public async Task Mcp_ProviderOnlyPolicy_RoundTrip()
    {
        var added = new List<string>();
        var handler = new Mock<HttpMessageHandler>();
        handler.SetupCapture(_ => true, request =>
        {
            var call = Body(request)["params"]!;
            if (call["name"]!.GetValue<string>() == "objstore_add_policy")
                added.Add(call["arguments"]!["id"]!.GetValue<string>());
        }, () => Json(JsonSerializer.Serialize(new
        {
            jsonrpc = "2.0",
            id = 1,
            result = new { content = new[] { new { type = "text", text = $"{{\"success\":true,\"policies\":{Listing}}}" } } }
        })));
        using var http = new HttpClient(handler.Object) { BaseAddress = new Uri("http://localhost:8081") };
        await RoundTrip(new McpClient(http), added);
    }

    [Fact]
    public async Task Grpc_ProviderOnlyPolicy_RoundTrip()
    {
        var response = new GetPoliciesResponse { Success = true };
        response.Policies.Add(new ProtoLifecyclePolicy
        {
            Id = "tagged", Prefix = "logs/", RetentionSeconds = 3600, Action = "delete", ProviderOnly = true
        });
        response.Policies.Add(new ProtoLifecyclePolicy
        {
            Id = "plain", Prefix = "tmp/", RetentionSeconds = 3600, Action = "delete"
        });
        var policies = await new GrpcClient(GrpcTestChannel.Unary(response)).GetPoliciesAsync();

        await AddCopies(new GrpcClient(GrpcTestChannel.Unary(new AddPolicyResponse { Success = true })), policies);
    }

    [Fact]
    public async Task Unix_ProviderOnlyPolicy_RoundTrip()
    {
        var added = new List<string>();
        var socketPath = Path.Combine(Path.GetTempPath(), $"objstore_test_{Guid.NewGuid():N}.sock");
        using var server = new Socket(AddressFamily.Unix, SocketType.Stream, ProtocolType.Unspecified);
        server.Bind(new UnixDomainSocketEndPoint(socketPath));
        server.Listen(1);
        var serving = Task.Run(async () =>
        {
            using var stream = new NetworkStream(await server.AcceptAsync(), ownsSocket: true);
            using var reader = new StreamReader(stream);
            while (await reader.ReadLineAsync() is { } line)
            {
                var request = JsonNode.Parse(line)!;
                var result = Listing;
                if (request["method"]!.GetValue<string>() == "add_policy")
                {
                    added.Add(request["params"]!["id"]!.GetValue<string>());
                    result = """{"status":"ok"}""";
                }

                var reply = new JsonObject
                {
                    ["jsonrpc"] = "2.0",
                    ["id"] = request["id"]!.DeepClone(),
                    ["result"] = JsonNode.Parse(result)
                };
                await stream.WriteAsync(Encoding.UTF8.GetBytes(reply.ToJsonString() + "\n"));
            }
        });

        try
        {
            using (var client = new UnixClient(socketPath))
            {
                await RoundTrip(client, added);
            }
            await serving;
        }
        finally
        {
            File.Delete(socketPath);
        }
    }

    /// <summary>A plain policy goes over the wire without the mark.</summary>
    [Fact]
    public void LifecyclePolicy_Json_ProviderOnly()
    {
        JsonSerializer.Serialize(new Models.LifecyclePolicy { Id = "p" }).Should().NotContain("provider_only");
        JsonSerializer.Serialize(new Models.LifecyclePolicy { Id = "p", ProviderOnly = true })
            .Should().Contain("\"provider_only\":true");
    }

    private static async Task RoundTrip(IObjectStoreClient client, List<string> added)
    {
        await AddCopies(client, await client.GetPoliciesAsync());
        added.Should().Equal("plain-copy");
    }

    private static async Task AddCopies(IObjectStoreClient client, List<Models.LifecyclePolicy> policies)
    {
        policies.Select(p => (p.Id, p.ProviderOnly)).Should().Equal(("tagged", true), ("plain", false));

        foreach (var policy in policies)
            policy.Id += "-copy";

        var refused = await Assert.ThrowsAsync<ValidationException>(() => client.AddPolicyAsync(policies[0]));
        refused.Message.Should().Be("only the storage provider can apply this lifecycle policy");
        (await client.AddPolicyAsync(policies[1])).Should().BeTrue();
    }

    /// <summary>An HTTP server with the /policies routes of the REST and QUIC transports.</summary>
    private static HttpClient PolicyServer(string baseAddress, List<string> added)
    {
        var handler = new Mock<HttpMessageHandler>();
        handler.SetupJson(request => request.Method == HttpMethod.Get, $"{{\"policies\":{Listing},\"count\":2}}");
        handler.SetupCapture(
            request => request.Method == HttpMethod.Post,
            request => added.Add(Body(request)["id"]!.GetValue<string>()),
            () => new HttpResponseMessage(HttpStatusCode.Created));
        return new HttpClient(handler.Object) { BaseAddress = new Uri(baseAddress) };
    }

    private static JsonNode Body(HttpRequestMessage request)
    {
        using var body = new StreamReader(request.Content!.ReadAsStream());
        return JsonNode.Parse(body.ReadToEnd())!;
    }

    private static HttpResponseMessage Json(string body) =>
        new(HttpStatusCode.OK) { Content = new StringContent(body, Encoding.UTF8, "application/json") };
}
