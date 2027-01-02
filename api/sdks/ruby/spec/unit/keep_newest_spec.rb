# frozen_string_literal: true

require "spec_helper"
require "objstore/proto/objstore_services_pb"

# Every transport sends and lists the number of backup sets a policy keeps, and
# refuses a count no server accepts before anything is sent.
RSpec.describe "keep_newest of lifecycle policies" do
  let(:listing) do
    [
      { "id" => "sets", "prefix" => "backups/", "retention_seconds" => 86_400,
        "action" => "delete", "keep_newest" => 3 },
      { "id" => "plain", "prefix" => "tmp/", "retention_seconds" => 86_400, "action" => "delete" }
    ]
  end
  # The policies that reached the wire, as hashes with string keys.
  let(:sent) { [] }

  shared_examples "a client that carries the count" do
    it "lists the count, and zero for a policy without one" do
      policies = client.get_policies[:policies]

      expect(policies.to_h { |p| [p.id, p.keep_newest] }).to eq("sets" => 3, "plain" => 0)
    end

    it "sends the count" do
      policy = ObjectStore::Models::LifecyclePolicy.new(listing.first)

      expect(client.add_policy(policy)[:success]).to be(true)
      expect(sent.map { |p| p["keep_newest"] }).to eq([3])
    end

    it "sends the largest count" do
      client.add_policy(listing.first.merge("keep_newest" => 2_147_483_647))

      expect(sent.map { |p| p["keep_newest"] }).to eq([2_147_483_647])
    end

    it "sends no count for a policy without one" do
      client.add_policy(listing.last)

      expect(sent.size).to eq(1)
      expect(sent.first).not_to have_key("keep_newest")
    end

    [-1, 2_147_483_648, 1.5, 3.0, "3", true].each do |count|
      it "does not send the count #{count.inspect}" do
        expect { client.add_policy(listing.first.merge("keep_newest" => count)) }
          .to raise_error(ObjectStore::InvalidKeepNewestError, /whole number/)
        expect(sent).to be_empty
      end
    end
  end

  def stub_policies(url)
    json = { "content-type" => "application/json" }
    stub_request(:get, url).to_return(status: 200, body: { policies: listing }.to_json, headers: json)
    stub_request(:post, url).to_return do |request|
      sent << JSON.parse(request.body)
      { status: 201, body: "{}", headers: json }
    end
  end

  describe ObjectStore::Clients::RestClient do
    let(:client) { described_class.new }

    before { stub_policies("http://localhost:8080/policies") }

    it_behaves_like "a client that carries the count"
  end

  describe ObjectStore::Clients::QuicClient do
    let(:client) { described_class.new }

    before { stub_policies("https://localhost:4433/policies") }

    it_behaves_like "a client that carries the count"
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
        # The JSON form of a message leaves out a field with its default value.
        wire = Objstore::V1::LifecyclePolicy.encode(request.policy)
        decoded = Objstore::V1::LifecyclePolicy.decode(wire)
        sent << JSON.parse(decoded.to_json(preserve_proto_fieldnames: true))
        Objstore::V1::AddPolicyResponse.new(success: true)
      end
    end

    it_behaves_like "a client that carries the count"
  end

  describe ObjectStore::Clients::McpClient do
    let(:client) { described_class.new }

    before do
      allow(client).to receive(:call_tool) do |name, args, &block|
        if name == "objstore_get_policies"
          block.call("success" => true, "policies" => listing)
        else
          sent << JSON.parse(args.to_json)
          block.call("success" => true)
        end
      end
    end

    it_behaves_like "a client that carries the count"
  end

  describe ObjectStore::Clients::UnixClient do
    let(:client) { described_class.new(socket_path: "/tmp/test.sock") }

    before do
      allow(client).to receive(:rpc_call) do |method, params, &block|
        if method == "get_policies"
          block.call(listing)
        else
          sent << JSON.parse(params.to_json)
          block.call("status" => "ok")
        end
      end
    end

    it_behaves_like "a client that carries the count"
  end

  describe ObjectStore::InvalidKeepNewestError do
    it "is a ValidationError" do
      expect(described_class.new).to be_a(ObjectStore::ValidationError)
    end
  end
end
