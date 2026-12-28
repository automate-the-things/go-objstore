# frozen_string_literal: true

require "spec_helper"
require "objstore/proto/objstore_services_pb"

# Every transport keeps the provider_only mark of a listed policy. Such a policy
# does not state its rule in full: added again it would match more objects, so
# no client sends it, under any ID.
RSpec.describe "provider-only lifecycle policies" do
  let(:listing) do
    [
      { "id" => "tagged", "prefix" => "logs/", "retention_seconds" => 3600,
        "action" => "delete", "provider_only" => true },
      { "id" => "plain", "prefix" => "tmp/", "retention_seconds" => 3600, "action" => "delete" }
    ]
  end
  # The policies that reached the wire.
  let(:sent) { [] }

  shared_examples "a client that keeps the mark" do
    let(:policies) { client.get_policies[:policies] }

    it "lists the mark" do
      expect(policies.to_h { |p| [p.id, p.provider_only] }).to eq("tagged" => true, "plain" => false)
    end

    it "does not send a marked policy" do
      tagged = policies.first
      tagged.id = "tagged-copy"

      expect { client.add_policy(tagged) }
        .to raise_error(ObjectStore::ProviderOnlyPolicyError, /only the storage provider/)
      expect(sent).to be_empty
    end

    it "does not send a marked policy given as a hash" do
      expect { client.add_policy(listing.first) }.to raise_error(ObjectStore::ProviderOnlyPolicyError)
      expect { client.add_policy(listing.first.transform_keys(&:to_sym)) }
        .to raise_error(ObjectStore::ProviderOnlyPolicyError)
      expect(sent).to be_empty
    end

    it "sends a plain policy again" do
      plain = policies.last
      plain.id = "plain-copy"

      expect(client.add_policy(plain)[:success]).to be(true)
      expect(sent.size).to eq(1)
    end
  end

  def stub_policies(url)
    json = { "content-type" => "application/json" }
    stub_request(:get, url).to_return(status: 200, body: { policies: listing }.to_json, headers: json)
    stub_request(:post, url).to_return do |request|
      sent << request.body
      { status: 201, body: "{}", headers: json }
    end
  end

  describe ObjectStore::Clients::RestClient do
    let(:client) { described_class.new }

    before { stub_policies("http://localhost:8080/policies") }

    it_behaves_like "a client that keeps the mark"
  end

  describe ObjectStore::Clients::QuicClient do
    let(:client) { described_class.new }

    before { stub_policies("https://localhost:4433/policies") }

    it_behaves_like "a client that keeps the mark"
  end

  describe ObjectStore::Clients::GrpcClient do
    let(:client) { described_class.new }

    before do
      stub = double("ObjectStore::Stub")
      allow(client).to receive(:ensure_stub)
      client.instance_variable_set(:@stub, stub)
      messages = listing.map { |p| Objstore::V1::LifecyclePolicy.new(p) }
      allow(stub).to receive(:get_policies)
        .and_return(Objstore::V1::GetPoliciesResponse.new(policies: messages, success: true))
      allow(stub).to receive(:add_policy) do |request, **_|
        sent << request
        Objstore::V1::AddPolicyResponse.new(success: true)
      end
    end

    it_behaves_like "a client that keeps the mark"
  end

  describe ObjectStore::Clients::McpClient do
    let(:client) { described_class.new }

    before do
      allow(client).to receive(:call_tool) do |name, args, &block|
        if name == "objstore_get_policies"
          block.call("success" => true, "policies" => listing)
        else
          sent << args
          block.call("success" => true)
        end
      end
    end

    it_behaves_like "a client that keeps the mark"
  end

  describe ObjectStore::Clients::UnixClient do
    let(:client) { described_class.new(socket_path: "/tmp/test.sock") }

    before do
      allow(client).to receive(:rpc_call) do |method, params, &block|
        if method == "get_policies"
          block.call(listing)
        else
          sent << params
          block.call("status" => "ok")
        end
      end
    end

    it_behaves_like "a client that keeps the mark"
  end

  describe ObjectStore::Models::LifecyclePolicy do
    it "keeps the mark in its hash and its JSON" do
      policy = described_class.new(listing.first)

      expect(described_class.new(policy.to_h).provider_only).to be(true)
      expect(described_class.new(JSON.parse(policy.to_json)).provider_only).to be(true)
    end

    it "is not marked by default, and its hash has no mark" do
      policy = described_class.new(listing.last)

      expect(policy.provider_only).to be(false)
      expect(policy.to_h).not_to have_key(:provider_only)
    end
  end

  describe ObjectStore::ProviderOnlyPolicyError do
    it "is a ValidationError" do
      expect(described_class.new).to be_a(ObjectStore::ValidationError)
    end
  end
end
