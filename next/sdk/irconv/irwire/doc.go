// Package irwire maps the in-process form of the conversion IR
// (sdk/irconv/canon) to and from its wire format (sub2api.ir.v1,
// sdk/gen/irv1). The core maps when it calls a plugin converter; the
// built-in converters never go through the wire format.
//
// A request is one message (EncodeRequest, DecodeRequest); a reply is a
// sequence of events (Encoder, Decoder). Going to the wire format and back
// gives the same request and the same reply, with these normal forms:
//
//   - a number of a typed parameter comes back as the shortest decimal of
//     its value (0.50 as 0.5);
//   - a parameter with a value its wire field cannot hold (a fractional
//     top_k, a non-string service tier) travels as an Ext under its name,
//     where a builder still finds it;
//   - an effort the enum does not name ("High", a level a provider added)
//     travels as the Ext "reasoning_effort" and comes back as the effort;
//   - the options of the client's reply (canon.ReplyOptions) travel as the
//     Ext "reply.include_usage", "reply.legacy_functions" and
//     "reply.reasoning_unrequested" and come back as the options;
//   - elements carry their client path (src); the path of a scalar inside
//     one is not carried and comes back as the IR path
//     ("sampling.temperature") or below the element's ("<src>.detail");
//   - a tool's details come back in a fixed order.
//
// What the wire format has and the in-process form has no place for yet is
// dropped on the way in: the search and facts events, Start.usage_in beyond
// a usage delta and an error's class.
//
// since.go keeps the minor version each field came with (Strip,
// UnknownLosses).
package irwire
