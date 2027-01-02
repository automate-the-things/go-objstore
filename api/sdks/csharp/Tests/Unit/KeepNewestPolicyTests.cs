using System.Net;
using System.Net.Sockets;
using System.Text;
using System.Text.Json;
using System.Text.Json.Nodes;
using FluentAssertions;
using Moq;
using ObjStore.SDK.Clients;
using ObjStore.SDK.Exceptions;
using Objstore.V1;
using Xunit;
using ProtoLifecyclePolicy = Objstore.V1.LifecyclePolicy;

namespace ObjStore.SDK.Tests.Unit;

/// <summary>
/// Every client lists and sends the number of backup sets a policy keeps, leaves a zero out of the
/// JSON, and refuses a negative count before it sends anything.
/// </summary>
public class KeepNewestPolicyTests
{
    private const string Listing =
        """
        [{"id":"sets","prefix":"backups/","retention_seconds":86400,"action":"delete","keep_newest":3},
         {"id":"plain","prefix":"tmp/","retention_seconds":86400,"action":"delete"}]
        """;

    [Fact]
    public async Task Rest_KeepNewest_RoundTrip()
    {
        var added = new List<JsonNode>();
        using var http = PolicyServer("http://localhost:8080", added);
        await RoundTrip(new RestClient(http), added);
    }

    [Fact]
    public async Task Quic_KeepNewest_RoundTrip()
    {
        var added = new List<JsonNode>();
        using var http = PolicyServer("https://localhost:4433", added);
        await RoundTrip(new QuicClient(http), added);
    }

    [Fact]
    public async Task Mcp_KeepNewest_RoundTrip()
    {
        var added = new List<JsonNode>();
        var handler = new Mock<HttpMessageHandler>();
        handler.SetupCapture(_ => true, request =>
        {
            var call = Body(request)["params"]!;
            if (call["name"]!.GetValue<string>() == "objstore_add_policy")
                added.Add(call["arguments"]!);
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
    public async Task Grpc_KeepNewest_RoundTrip()
    {
        var response = new GetPoliciesResponse { Success = true };
        response.Policies.Add(new ProtoLifecyclePolicy { Id = "sets", Action = "delete", KeepNewest = 3 });
        response.Policies.Add(new ProtoLifecyclePolicy { Id = "plain", Action = "delete" });
        var policies = await new GrpcClient(GrpcTestChannel.Unary(response)).GetPoliciesAsync();

        var requests = new List<AddPolicyRequest>();
        var channel = GrpcTestChannel.Recording(
            AddPolicyRequest.Parser, requests, new AddPolicyResponse { Success = true });
        await AddAgain(new GrpcClient(channel), policies);

        requests.Select(r => r.Policy.KeepNewest).Should().Equal(3, 0);
    }

    [Fact]
    public async Task Unix_KeepNewest_RoundTrip()
    {
        var added = new List<JsonNode>();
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
                    added.Add(request["params"]!);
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

    private static async Task RoundTrip(IObjectStoreClient client, List<JsonNode> added)
    {
        await AddAgain(client, await client.GetPoliciesAsync());

        added.Select(p => p["id"]!.GetValue<string>()).Should().Equal("sets", "plain");
        added[0]["keep_newest"]!.GetValue<int>().Should().Be(3);
        added[1].AsObject().ContainsKey("keep_newest").Should().BeFalse();
    }

    /// <summary>Checks the listed counts, tries a negative one, and adds the listed policies again.</summary>
    private static async Task AddAgain(IObjectStoreClient client, List<Models.LifecyclePolicy> policies)
    {
        policies.Select(p => (p.Id, p.KeepNewest)).Should().Equal(("sets", 3), ("plain", 0));

        var negative = new Models.LifecyclePolicy { Id = "negative", Action = "delete", KeepNewest = -1 };
        var refused = await Assert.ThrowsAsync<ValidationException>(() => client.AddPolicyAsync(negative));
        refused.Message.Should().Be("keep_newest must be a whole number from 0 to 2147483647");

        foreach (var policy in policies)
            (await client.AddPolicyAsync(policy)).Should().BeTrue();
    }

    /// <summary>An HTTP server with the /policies routes of the REST and QUIC transports.</summary>
    private static HttpClient PolicyServer(string baseAddress, List<JsonNode> added)
    {
        var handler = new Mock<HttpMessageHandler>();
        handler.SetupJson(request => request.Method == HttpMethod.Get, $"{{\"policies\":{Listing},\"count\":2}}");
        handler.SetupCapture(
            request => request.Method == HttpMethod.Post,
            request => added.Add(Body(request)),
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
